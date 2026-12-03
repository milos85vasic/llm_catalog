package plugin

// Client makes an out-of-process provider look exactly like an in-process one.
// Failures are attributed to the plugin and never corrupt catalogue data.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"llm-catalog/pkg/provider"
)

// DefaultTimeout bounds one plugin call when no WithTimeout option is given.
//
// Fifteen seconds is longer than any local provider should need and shorter than a scan
// stage is allowed to take, so a wedged plugin is blamed for its own delay instead of
// stalling the run. It is configurable per client because a provider that legitimately
// proxies a slow upstream needs a different budget.
const DefaultTimeout = 15 * time.Second

// DialFunc establishes a connection to the plugin. It matches (*net.Dialer).DialContext, so
// the default works unchanged and a test can substitute a listener it controls.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Option customises a Client at construction.
type Option func(*Client)

// WithTimeout sets the per-call budget. A non-positive value is rejected by NewClient
// rather than silently replaced, because a zero timeout would make every call fail with a
// confusing deadline error.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) { c.timeout = d }
}

// WithDialer replaces the connection function, for tests and for transports that need custom
// socket options.
func WithDialer(d DialFunc) Option {
	return func(c *Client) {
		if d != nil {
			c.dial = d
		}
	}
}

// Client adapts a plugin process to the provider interfaces.
//
// It implements provider.Searcher, provider.Detailer, provider.AvailabilityReporter and
// provider.ArtworkLister, and answers provider.ErrUnsupported for a capability its manifest
// does not declare — which is what lets the registry treat an external provider and a
// built-in one identically.
//
// Each call dials a fresh connection and closes it. That is deliberate: a local Unix connect
// costs microseconds, and it means a call that times out or trips a protocol violation
// cannot desynchronise the next one — there is no half-read line left on a shared stream, and
// concurrent callers need no interleaving lock. The cost of that safety is one socket pair
// per call, which is the right trade for a provider called a few times per movie.
type Client struct {
	socketPath string
	timeout    time.Duration
	dial       DialFunc

	// nextID numbers requests so a response can be matched to its request. A per-client
	// counter (not a constant) means a stale or duplicated response from another call is
	// caught as a mismatch instead of being accepted as an answer.
	nextID atomic.Uint64

	// mu guards manifest/caps, which Describe refreshes while other goroutines read them.
	mu       atomic.Pointer[cachedManifest]
	provider string
}

// cachedManifest keeps the identity fields immutable once published so readers never see a
// half-updated manifest.
type cachedManifest struct {
	manifest Manifest
	caps     []provider.Capability
}

// Compile-time proof that the adapter really satisfies the contracts it claims. Without this
// a rename in pkg/provider would surface only at a distant call site.
var (
	_ provider.Provider             = (*Client)(nil)
	_ provider.Searcher             = (*Client)(nil)
	_ provider.Detailer             = (*Client)(nil)
	_ provider.AvailabilityReporter = (*Client)(nil)
	_ provider.ArtworkLister        = (*Client)(nil)
)

// NewClient connects to the plugin at socketPath and fetches its manifest.
//
// Construction fails on an unreachable plugin or an invalid manifest: the registry needs the
// identity to register the provider and cannot work with a placeholder, so a client that
// cannot describe itself must not exist. The manifest fetch is bounded by the client timeout
// (context.Background is used because the signature has no caller context); call Describe
// later to refresh it, which is how a restarted plugin's new version is picked up.
//
// A broken or absent plugin therefore produces an error here, never a panic and never a
// client that fabricates an identity.
func NewClient(socketPath string, opts ...Option) (*Client, error) {
	if socketPath == "" {
		return nil, errors.New("plugin: NewClient requires a socket path")
	}
	c := &Client{
		socketPath: socketPath,
		timeout:    DefaultTimeout,
		dial:       (&net.Dialer{}).DialContext,
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if c.timeout <= 0 {
		return nil, fmt.Errorf("plugin: timeout must be positive, got %v", c.timeout)
	}

	m, err := c.Describe(context.Background())
	if err != nil {
		return nil, err
	}
	c.provider = m.ID
	return c, nil
}

// Describe fetches the manifest, validates it, and adopts it for Identity and Capabilities.
//
// It is exported because a plugin can be upgraded in place: re-describing refreshes the
// version and capability set without rebuilding the caller.
func (c *Client) Describe(ctx context.Context) (Manifest, error) {
	var m Manifest
	if err := c.call(ctx, MethodDescribe, nil, &m); err != nil {
		return Manifest{}, fmt.Errorf("plugin %s: describe: %w", c.describeTarget(), err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, fmt.Errorf("plugin %s: describe: %w", c.describeTarget(), err)
	}
	c.mu.Store(&cachedManifest{manifest: m, caps: m.ProviderCapabilities()})
	c.provider = m.ID
	return m, nil
}

// describeTarget names the peer in error messages before its manifest is known, then by id.
func (c *Client) describeTarget() string {
	if c.provider != "" {
		return fmt.Sprintf("%q", c.provider)
	}
	return fmt.Sprintf("at %q", c.socketPath)
}

// Identity reports who the plugin says it is.
func (c *Client) Identity() provider.Identity {
	cached := c.mu.Load()
	if cached == nil {
		// Unreachable for a NewClient-built client; a nil cache would mean no manifest was
		// ever verified, and inventing one here would be fabricated data.
		return provider.Identity{}
	}
	return cached.manifest.Identity()
}

// Capabilities reports what the plugin declared it can do.
func (c *Client) Capabilities() []provider.Capability {
	cached := c.mu.Load()
	if cached == nil {
		return []provider.Capability{}
	}
	out := make([]provider.Capability, len(cached.caps))
	copy(out, cached.caps)
	return out
}

// Health asks the plugin how it is doing.
//
// It never returns an error — the provider.Provider contract has none — so a transport
// failure is reported as HealthDegraded with the real cause in Reason. Degraded rather than
// cooling_down is deliberate: this method must not decide policy (that belongs to the
// caller's cooldown machinery), and Usable() staying true keeps a transient blip from
// silently removing the provider from the run.
func (c *Client) Health(ctx context.Context) provider.Health {
	var res HealthResult
	if err := c.call(ctx, MethodHealth, nil, &res); err != nil {
		return provider.Health{State: provider.HealthDegraded, Reason: "plugin did not answer a health check: " + err.Error()}
	}
	return healthFromDTO(res)
}

// healthFromDTO maps a wire health result onto provider.Health.
//
// An unrecognised state is reported as HealthUnknown with the offending value in Reason
// instead of being mapped to something convenient: an operator must be able to see that the
// plugin said something this service does not understand.
func healthFromDTO(res HealthResult) provider.Health {
	h := provider.Health{State: provider.HealthState(res.State), Reason: res.Reason}
	switch h.State {
	case provider.HealthHealthy, provider.HealthDegraded, provider.HealthCoolingDown,
		provider.HealthAuthFailed, provider.HealthDisabled, provider.HealthUnknown:
	default:
		return provider.Health{
			State:  provider.HealthUnknown,
			Reason: fmt.Sprintf("plugin reported unrecognised health state %q (reason given: %q)", res.State, res.Reason),
		}
	}
	if res.RetryAfter != "" {
		t, err := time.Parse(time.RFC3339, res.RetryAfter)
		if err != nil {
			h.Reason = fmt.Sprintf("%s (unparseable retry_after %q: %v)", h.Reason, res.RetryAfter, err)
			return h
		}
		h.RetryAfter = t
	}
	return h
}

// Search asks the plugin for candidates.
//
// A not_found answer is a healthy empty result, not an error: "no movie is called that" is a
// definitive answer and treating it as a failure would make the fallback chain retry a
// provider that already answered.
func (c *Client) Search(ctx context.Context, q provider.Query) ([]provider.Candidate, error) {
	if err := c.requireCapability(provider.CapSearch); err != nil {
		return nil, err
	}
	var res SearchResult
	if err := c.call(ctx, MethodSearch, SearchParams{Query: queryToDTO(q)}, &res); err != nil {
		if isNotFound(err) {
			return []provider.Candidate{}, nil
		}
		return nil, fmt.Errorf("plugin %q: search %q: %w", c.provider, q.Title, err)
	}
	return candidatesFromDTO(res.Candidates), nil
}

// Details resolves one movie.
//
// A not_found answer returns a nil Record with a nil error: the provider answered, and its
// answer was "I do not know this movie". Callers must treat a nil record as a no-match rather
// than as a value to dereference.
func (c *Client) Details(ctx context.Context, ref provider.Ref) (*provider.Record, error) {
	if err := c.requireCapability(provider.CapDetails); err != nil {
		return nil, err
	}
	var res DetailsResult
	if err := c.call(ctx, MethodDetails, RefParams{Ref: refToDTO(ref)}, &res); err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("plugin %q: details: %w", c.provider, err)
	}
	rec := recordFromDTO(res.Record)
	return &rec, nil
}

// Availability lists streaming offers. A not_found answer is a healthy empty list.
func (c *Client) Availability(ctx context.Context, ref provider.Ref) ([]provider.Availability, error) {
	if err := c.requireCapability(provider.CapAvailability); err != nil {
		return nil, err
	}
	var res AvailabilityResult
	if err := c.call(ctx, MethodAvailability, RefParams{Ref: refToDTO(ref)}, &res); err != nil {
		if isNotFound(err) {
			return []provider.Availability{}, nil
		}
		return nil, fmt.Errorf("plugin %q: availability: %w", c.provider, err)
	}
	return availabilityFromDTO(res.Offers), nil
}

// Artwork lists images. A not_found answer is a healthy empty list.
func (c *Client) Artwork(ctx context.Context, ref provider.Ref) ([]provider.Artwork, error) {
	if err := c.requireCapability(provider.CapArtwork); err != nil {
		return nil, err
	}
	var res ArtworkResult
	if err := c.call(ctx, MethodArtwork, RefParams{Ref: refToDTO(ref)}, &res); err != nil {
		if isNotFound(err) {
			return []provider.Artwork{}, nil
		}
		return nil, fmt.Errorf("plugin %q: artwork: %w", c.provider, err)
	}
	return artworkFromDTO(res.Artwork), nil
}

// requireCapability refuses undeclared work before touching the socket.
//
// The check comes first on purpose: a provider that never promised a capability must not be
// contacted to find out, and the resulting error must be recognisable as "unsupported"
// rather than as a transport failure.
func (c *Client) requireCapability(cap provider.Capability) error {
	cached := c.mu.Load()
	if cached == nil || !cached.manifest.Declares(cap) {
		return &UnsupportedError{ProviderID: c.provider, Capability: cap}
	}
	return nil
}

// isNotFound reports whether err is the provider's definitive no-match answer.
func isNotFound(err error) bool {
	var re *RemoteError
	return errors.As(err, &re) && re.Code == CodeNotFound
}

// call performs one request/response exchange under its own connection and deadline.
//
// The bound is enforced three ways because a plugin is a process this service does not
// control: the context deadline, a socket write/read deadline derived from it, and a watcher
// that closes the connection when the context is cancelled — so cancellation unblocks a read
// that is already in progress instead of waiting for the deadline.
func (c *Client) call(ctx context.Context, method string, params any, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	callCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	conn, err := c.dial(callCtx, "unix", c.socketPath)
	if err != nil {
		return fmt.Errorf("dial %s: %w", c.socketPath, err)
	}
	defer conn.Close()

	if deadline, ok := callCtx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return fmt.Errorf("set deadline on %s: %w", c.socketPath, err)
		}
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-callCtx.Done():
			// Closing the connection is the only portable way to abort a blocked Read.
			_ = conn.Close()
		case <-stop:
		}
	}()

	var rawParams []byte
	if params != nil {
		rawParams, err = marshalParams(params)
		if err != nil {
			return err
		}
	}
	id := c.nextID.Add(1)
	req := Request{Protocol: ProtocolVersion, ID: id, Method: method, Params: rawParams}

	line, err := encodeLine(req)
	if err != nil {
		return err
	}
	if _, err := conn.Write(line); err != nil {
		return wrapTransport(callCtx, "write "+method, err)
	}

	r := bufio.NewReader(conn)
	respLine, err := readBoundedLine(r, MaxLineBytes)
	if err != nil {
		if errors.Is(err, io.EOF) {
			// A peer that accepts a request and closes before answering has broken the exchange;
			// the caller must see a protocol violation, not an empty success.
			return fmt.Errorf("%s: %w", method, &ViolationError{Reason: "connection closed before a response was sent"})
		}
		return wrapTransport(callCtx, "read "+method, err)
	}

	var resp Response
	if err := decodeLine(respLine, &resp); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if resp.ID != id {
		return fmt.Errorf("%s: %w", method, &ViolationError{Reason: fmt.Sprintf("response id %d does not match request id %d", resp.ID, id)})
	}
	switch {
	case resp.Error != nil && len(resp.Result) > 0:
		return fmt.Errorf("%s: %w", method, &ViolationError{Reason: "response carries both result and error"})
	case resp.Error != nil:
		if resp.Error.Code == "" {
			return fmt.Errorf("%s: %w", method, &ViolationError{Reason: "error response carries no code"})
		}
		return remoteError(c.provider, method, resp.Error)
	case len(resp.Result) == 0:
		return fmt.Errorf("%s: %w", method, &ViolationError{Reason: "response carries neither result nor error"})
	}

	if err := decodeLine(resp.Result, result); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return nil
}

// marshalParams encodes a params body, keeping it as raw JSON so the envelope stays
// byte-identical to what the params type declares.
func marshalParams(params any) ([]byte, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("plugin: encode params: %w", err)
	}
	return raw, nil
}

// wrapTransport explains a transport failure in the operator's terms: a spent budget or a
// cancellation is reported as such, so a caller can tell "the plugin is slow" from "the plugin
// is broken".
//
// A socket-level timeout is translated to context.DeadlineExceeded because the only deadline
// ever set on a call's socket is that call's budget: whether the kernel timer or the context
// watchdog fires first is an implementation detail the caller must not have to know.
func wrapTransport(ctx context.Context, op string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%s: %w (cause: %v)", op, ctxErr, err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%s: %w (cause: %v)", op, context.DeadlineExceeded, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// remoteError converts a provider-reported error into the caller's vocabulary, keeping the
// code and the message intact. RemoteError.Unwrap is what makes a provider-side "unsupported"
// answer satisfy errors.Is(err, provider.ErrUnsupported).
func remoteError(providerID, method string, body *ErrorBody) error {
	return &RemoteError{ProviderID: providerID, Method: method, Code: body.Code, Message: body.Message}
}

// RemoteError is an error the plugin itself reported.
//
// It carries Code because the code, not the message, is what callers branch on: nothing here
// matches on Message, and a plugin is free to word it however it likes.
type RemoteError struct {
	// ProviderID is the plugin that reported the error.
	ProviderID string
	// Method is the protocol method that failed.
	Method string
	// Code is one of the Code* constants.
	Code string
	// Message is the provider's human-readable explanation.
	Message string
}

// Error implements error.
func (e *RemoteError) Error() string {
	return fmt.Sprintf("plugin %q: %s failed: %s: %s", e.ProviderID, e.Method, e.Code, e.Message)
}

// Unwrap exposes provider.ErrUnsupported for a provider-side unsupported answer, and nothing
// for any other code: mapping every code onto a sentinel would erase the provider's own
// distinction between "I cannot do this" and "I failed".
func (e *RemoteError) Unwrap() error {
	if e.Code == CodeUnsupported {
		return provider.ErrUnsupported
	}
	return nil
}

// UnsupportedError is returned when a capability is requested that the manifest does not
// declare, and by a provider that answered CodeUnsupported.
//
// It wraps provider.ErrUnsupported so errors.Is(err, provider.ErrUnsupported) works for a
// built-in and an external provider alike — the caller must not need to know which it is.
type UnsupportedError struct {
	// ProviderID is the plugin that cannot do this.
	ProviderID string
	// Capability is the capability that was refused.
	Capability provider.Capability
}

// Error implements error.
func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("%v: plugin %q does not declare %q", provider.ErrUnsupported, e.ProviderID, e.Capability)
}

// Unwrap allows errors.Is(err, provider.ErrUnsupported).
func (e *UnsupportedError) Unwrap() error { return provider.ErrUnsupported }
