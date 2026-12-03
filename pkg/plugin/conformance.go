// Conformance: the suite every external provider must pass.
//
// This file imports "testing" on purpose. The suite is not test-internal decoration — it is
// the contract a third party runs against their own process before they ask this service to
// call it, exactly as golang.org/x/net/nettest exposes a suite that takes a *testing.T. A
// hand-rolled reporter interface would buy nothing but a second way to write assertions.
package plugin

// Conformance is the reusable bar every external provider must clear. It is
// deliberately importable: a plugin author can run the same suite we run.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"llm-catalog/pkg/provider"
)

// Fixtures are the inputs the conformance suite needs to test a provider's real answers.
//
// They cannot be invented by the suite: only the provider's author knows a title it resolves
// and a title it must refuse. Supplying them is what keeps the suite honest — a suite that
// guessed would either pass a provider that knows nothing or fail one that is perfectly good
// but has a different catalogue.
type Fixtures struct {
	// SearchQuery must match at least one film in the provider's catalogue.
	SearchQuery provider.Query
	// KnownRef must resolve to a full record through Details.
	KnownRef provider.Ref
	// MissingRef must produce a definitive not_found from Details.
	MissingRef provider.Ref
	// MissingQuery must produce no candidates, without being an error.
	MissingQuery provider.Query
}

// validate reports which fixture is missing, naming it, so a plugin author is never left
// guessing why the suite refused to run.
func (f Fixtures) validate() error {
	switch {
	case f.SearchQuery.Title == "" && f.SearchQuery.TMDBID == 0 && f.SearchQuery.IMDbID == "":
		return errors.New("Fixtures.SearchQuery must identify a film the provider can find")
	case f.KnownRef.TMDBID == 0 && f.KnownRef.IMDbID == "" && f.KnownRef.Title == "":
		return errors.New("Fixtures.KnownRef must identify a film the provider can resolve")
	case f.MissingRef.TMDBID == 0 && f.MissingRef.IMDbID == "" && f.MissingRef.Title == "":
		return errors.New("Fixtures.MissingRef must identify a film the provider cannot resolve")
	case f.MissingQuery.Title == "" && f.MissingQuery.TMDBID == 0 && f.MissingQuery.IMDbID == "":
		return errors.New("Fixtures.MissingQuery must be a query the provider cannot answer")
	}
	return nil
}

// Suite is the reusable conformance test for an out-of-process provider.
//
// It is runnable against a provider in two ways: point SocketPath at the provider's Unix
// socket, or supply Dial when the socket is reached some other way (a test listener in the
// same process, a proxy, a namespaced path). Both are the same code path, which is the point
// — the in-process reference host and a real subprocess are held to one standard.
//
// Both halves of the protocol are covered: the provider's own behaviour (manifest, health,
// search, details, not-found, and its rejection of unknown methods, malformed params, a
// foreign protocol string and an oversized line) and this service's client behaviour against
// a misbehaving host (id mismatch, an oversized response, a hang, an absent socket), because
// an external provider is only usable if both sides fail safely.
//
// Typical use, from a provider author's own test:
//
//	plugin.Suite{
//	    SocketPath: "/run/my-plugin.sock",
//	    Fixtures:   plugin.Fixtures{...},
//	}.Run(t)
type Suite struct {
	// SocketPath is the provider's Unix socket. It is ignored when Dial is set.
	SocketPath string
	// Dial reaches the provider. When nil, SocketPath is dialled with the default dialer.
	Dial DialFunc
	// Fixtures are the provider-specific inputs the suite needs. Required.
	Fixtures Fixtures
	// Timeout bounds every call the suite makes. Zero means DefaultTimeout.
	Timeout time.Duration
}

// Run executes the whole suite as subtests of t.
//
// Every check is a subtest so a provider author sees precisely which rule failed; a missing
// fixture or a nil transport fails immediately rather than skipping, because a skipped
// conformance run would let an unusable provider look acceptable.
func (s Suite) Run(t *testing.T) {
	t.Helper()
	if s.Dial == nil {
		if s.SocketPath == "" {
			t.Fatal("conformance: Suite needs SocketPath or Dial")
		}
		path := s.SocketPath
		s.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}
	}
	if err := s.Fixtures.validate(); err != nil {
		t.Fatalf("conformance: %v", err)
	}
	if s.Timeout <= 0 {
		s.Timeout = DefaultTimeout
	}

	t.Run("ManifestIsValid", s.checkManifest)
	t.Run("ClientMirrorsManifest", s.checkClientMirrorsManifest)
	t.Run("HealthIsActionable", s.checkHealth)
	t.Run("SearchFindsCandidates", s.checkSearch)
	t.Run("DetailsResolvesKnownRef", s.checkDetails)
	t.Run("NotFoundIsHealthy", s.checkNotFoundIsHealthy)
	t.Run("RejectsUnknownMethod", s.checkRejectsUnknownMethod)
	t.Run("RejectsMalformedParams", s.checkRejectsMalformedParams)
	t.Run("RejectsForeignProtocol", s.checkRejectsForeignProtocol)
	t.Run("RejectsOversizedLine", s.checkRejectsOversizedLine)
	t.Run("ClientRejectsIDMismatch", s.checkClientRejectsIDMismatch)
	t.Run("ClientRejectsOversizedResponse", s.checkClientRejectsOversizedResponse)
	t.Run("ClientBoundsHungCall", s.checkClientBoundsHungCall)
	t.Run("ClientFailsOnAbsentSocket", s.checkClientFailsOnAbsentSocket)
}

// client builds the adapter the suite tests, bound to this suite's transport.
func (s Suite) client(t *testing.T, opts ...Option) *Client {
	t.Helper()
	opts = append([]Option{WithDialer(s.Dial), WithTimeout(s.Timeout)}, opts...)
	c, err := NewClient("conformance", opts...)
	if err != nil {
		t.Fatalf("conformance: NewClient against the provider under test failed: %v", err)
	}
	return c
}

// ctx returns a bounded context for one suite call.
func (s Suite) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), s.Timeout)
}

// encodeRequest renders one request line, failing the test if it cannot be encoded.
func (s Suite) encodeRequest(t *testing.T, req Request) []byte {
	t.Helper()
	line, err := encodeLine(req)
	if err != nil {
		t.Fatalf("conformance: encode request %+v: %v", req, err)
	}
	return line
}

// exchange writes one raw payload and reads one raw response line.
func (s Suite) exchange(t *testing.T, payload []byte) ([]byte, error) {
	t.Helper()
	ctx, cancel := s.ctx()
	defer cancel()

	conn, err := s.Dial(ctx, "unix", "conformance")
	if err != nil {
		t.Fatalf("conformance: dial provider: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(s.Timeout)); err != nil {
		t.Fatalf("conformance: set deadline: %v", err)
	}
	if _, err := conn.Write(payload); err != nil {
		return nil, err
	}
	return readBoundedLine(bufio.NewReader(conn), MaxLineBytes)
}

// call performs one request and requires a decodable response line.
func (s Suite) call(t *testing.T, req Request) Response {
	t.Helper()
	line, err := s.exchange(t, s.encodeRequest(t, req))
	if err != nil {
		t.Fatalf("conformance: %s: exchange: %v", req.Method, err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("conformance: %s: response is not JSON: %v (line %q)", req.Method, err, truncateForLog(line))
	}
	if resp.ID != req.ID {
		t.Fatalf("conformance: %s: response id %d does not echo request id %d", req.Method, resp.ID, req.ID)
	}
	return resp
}

// describe fetches and validates the manifest over the raw protocol.
func (s Suite) describe(t *testing.T) Manifest {
	t.Helper()
	resp := s.call(t, Request{Protocol: ProtocolVersion, ID: 1, Method: MethodDescribe})
	if resp.Error != nil {
		t.Fatalf("conformance: describe failed: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	var m Manifest
	if err := json.Unmarshal(resp.Result, &m); err != nil {
		t.Fatalf("conformance: describe result is not a manifest: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("conformance: manifest is not usable: %v", err)
	}
	return m
}

// expectErrorCode requires an error response with the given code.
func expectErrorCode(t *testing.T, what string, resp Response, want string) {
	t.Helper()
	if resp.Error == nil {
		t.Fatalf("conformance: %s: expected error code %q, got a result: %s", what, want, truncateForLog(resp.Result))
	}
	if resp.Error.Code != want {
		t.Fatalf("conformance: %s: expected error code %q, got %q (%s)", what, want, resp.Error.Code, resp.Error.Message)
	}
	if resp.Error.Message == "" {
		t.Fatalf("conformance: %s: error code %q carried no message, so a human cannot act on it", what, want)
	}
}

func (s Suite) checkManifest(t *testing.T) {
	m := s.describe(t)
	if m.ID == "" || m.Name == "" || m.Version == "" || m.Kind == "" {
		t.Fatalf("conformance: manifest must fill id, name, version and kind, got %+v", m)
	}
	if m.Protocol != ProtocolVersion {
		t.Fatalf("conformance: manifest protocol is %q, want %q", m.Protocol, ProtocolVersion)
	}
	for _, c := range m.ProviderCapabilities() {
		if !c.Valid() {
			t.Fatalf("conformance: manifest declares unknown capability %q", c)
		}
	}
}

func (s Suite) checkClientMirrorsManifest(t *testing.T) {
	m := s.describe(t)
	c := s.client(t)

	identity := c.Identity()
	if identity.ID != m.ID || identity.Name != m.Name || identity.Version != m.Version || identity.Kind != provider.Kind(m.Kind) {
		t.Fatalf("conformance: client identity %+v does not mirror manifest %+v", identity, m)
	}

	caps := c.Capabilities()
	if len(caps) != len(m.Capabilities) {
		t.Fatalf("conformance: client reports %d capabilities, manifest declares %d", len(caps), len(m.Capabilities))
	}
	for i, want := range m.ProviderCapabilities() {
		if caps[i] != want {
			t.Fatalf("conformance: capability %d is %q, manifest declares %q", i, caps[i], want)
		}
	}

	// An undeclared capability must be refused before the provider is contacted, and the
	// refusal must be recognisable through provider.ErrUnsupported.
	ctx, cancel := s.ctx()
	defer cancel()
	for _, undeclared := range []provider.Capability{provider.CapSearch, provider.CapDetails, provider.CapAvailability, provider.CapArtwork} {
		if m.Declares(undeclared) {
			continue
		}
		var err error
		switch undeclared {
		case provider.CapSearch:
			_, err = c.Search(ctx, s.Fixtures.SearchQuery)
		case provider.CapDetails:
			_, err = c.Details(ctx, s.Fixtures.KnownRef)
		case provider.CapAvailability:
			_, err = c.Availability(ctx, s.Fixtures.KnownRef)
		case provider.CapArtwork:
			_, err = c.Artwork(ctx, s.Fixtures.KnownRef)
		}
		if !errors.Is(err, provider.ErrUnsupported) {
			t.Fatalf("conformance: %q is not declared by the manifest but the call returned %v, want provider.ErrUnsupported", undeclared, err)
		}
	}
}

func (s Suite) checkHealth(t *testing.T) {
	c := s.client(t)
	ctx, cancel := s.ctx()
	defer cancel()

	h := c.Health(ctx)
	switch h.State {
	case provider.HealthHealthy, provider.HealthDegraded, provider.HealthCoolingDown,
		provider.HealthAuthFailed, provider.HealthDisabled, provider.HealthUnknown:
	default:
		t.Fatalf("conformance: health state %q is not one this service understands", h.State)
	}
	if !h.Usable() && h.Reason == "" {
		t.Fatalf("conformance: health state %q is not usable but gives no reason", h.State)
	}
}

func (s Suite) checkSearch(t *testing.T) {
	c := s.client(t)
	ctx, cancel := s.ctx()
	defer cancel()

	candidates, err := c.Search(ctx, s.Fixtures.SearchQuery)
	if err != nil {
		t.Fatalf("conformance: search %+v failed: %v", s.Fixtures.SearchQuery, err)
	}
	if len(candidates) == 0 {
		t.Fatalf("conformance: search %+v returned no candidates, but the fixture promises a match", s.Fixtures.SearchQuery)
	}
	manifestID := c.Identity().ID
	for i, cand := range candidates {
		if cand.Title == "" {
			t.Fatalf("conformance: candidate %d has no title, so it cannot be matched: %+v", i, cand)
		}
		if cand.ProviderID != "" && cand.ProviderID != manifestID {
			t.Fatalf("conformance: candidate %d attributes itself to %q but the manifest id is %q", i, cand.ProviderID, manifestID)
		}
	}

	// A query the provider cannot answer is a healthy empty result, never an error.
	empty, err := c.Search(ctx, s.Fixtures.MissingQuery)
	if err != nil {
		t.Fatalf("conformance: an unanswerable query must not be an error, got %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("conformance: an unanswerable query returned %d candidates: %+v", len(empty), empty)
	}
}

func (s Suite) checkDetails(t *testing.T) {
	c := s.client(t)
	ctx, cancel := s.ctx()
	defer cancel()

	rec, err := c.Details(ctx, s.Fixtures.KnownRef)
	if err != nil {
		t.Fatalf("conformance: details %+v failed: %v", s.Fixtures.KnownRef, err)
	}
	if rec == nil {
		t.Fatalf("conformance: details %+v returned no record and no error", s.Fixtures.KnownRef)
	}
	if rec.Title == "" {
		t.Fatalf("conformance: details %+v returned a record with no title: %+v", s.Fixtures.KnownRef, rec)
	}
	if s.Fixtures.KnownRef.TMDBID != 0 && rec.TMDBID != 0 && rec.TMDBID != s.Fixtures.KnownRef.TMDBID {
		t.Fatalf("conformance: details of tmdb_id=%d returned a record for tmdb_id=%d", s.Fixtures.KnownRef.TMDBID, rec.TMDBID)
	}
}

func (s Suite) checkNotFoundIsHealthy(t *testing.T) {
	c := s.client(t)
	ctx, cancel := s.ctx()
	defer cancel()

	rec, err := c.Details(ctx, s.Fixtures.MissingRef)
	if err != nil {
		t.Fatalf("conformance: details of an unknown film must be a no-match, not an error: %v", err)
	}
	if rec != nil {
		t.Fatalf("conformance: details of an unknown film returned a record: %+v", rec)
	}

	// Availability and artwork are checked only when the manifest declares them; an undeclared
	// capability is covered by ClientMirrorsManifest and must not be reached here.
	if declared(c, provider.CapAvailability) {
		offers, err := c.Availability(ctx, s.Fixtures.MissingRef)
		if err != nil {
			t.Fatalf("conformance: availability of an unknown film must be a no-match: %v", err)
		}
		if len(offers) != 0 {
			t.Fatalf("conformance: availability of an unknown film returned %d offers", len(offers))
		}
	}
	if declared(c, provider.CapArtwork) {
		art, err := c.Artwork(ctx, s.Fixtures.MissingRef)
		if err != nil {
			t.Fatalf("conformance: artwork of an unknown film must be a no-match: %v", err)
		}
		if len(art) != 0 {
			t.Fatalf("conformance: artwork of an unknown film returned %d images", len(art))
		}
	}

	// The raw protocol must also say not_found, not something a caller could mistake for a
	// transient failure.
	resp := s.call(t, Request{
		Protocol: ProtocolVersion,
		ID:       11,
		Method:   MethodDetails,
		Params:   mustRawJSON(t, RefParams{Ref: refToDTO(s.Fixtures.MissingRef)}),
	})
	expectErrorCode(t, "details of an unknown film over the raw protocol", resp, CodeNotFound)
}

// declared reports whether the provider under test declared c.
func declared(c *Client, cap provider.Capability) bool {
	for _, have := range c.Capabilities() {
		if have == cap {
			return true
		}
	}
	return false
}

func (s Suite) checkRejectsUnknownMethod(t *testing.T) {
	resp := s.call(t, Request{Protocol: ProtocolVersion, ID: 21, Method: "definitely.not.a.method"})
	expectErrorCode(t, "unknown method", resp, CodeUnknownMethod)
}

func (s Suite) checkRejectsMalformedParams(t *testing.T) {
	// A wrong JSON type for a documented field.
	resp := s.call(t, Request{
		Protocol: ProtocolVersion,
		ID:       31,
		Method:   MethodSearch,
		Params:   mustRawJSON(t, map[string]any{"query": map[string]any{"title": 42}}),
	})
	expectErrorCode(t, "search with a non-string title", resp, CodeInvalidRequest)

	// A params body that is not an object at all.
	resp = s.call(t, Request{
		Protocol: ProtocolVersion,
		ID:       32,
		Method:   MethodDetails,
		Params:   mustRawJSON(t, "not-an-object"),
	})
	expectErrorCode(t, "details with a string params body", resp, CodeInvalidRequest)

	// A well-formed params object that names nothing to look up.
	resp = s.call(t, Request{
		Protocol: ProtocolVersion,
		ID:       33,
		Method:   MethodDetails,
		Params:   mustRawJSON(t, RefParams{}),
	})
	expectErrorCode(t, "details with an empty ref", resp, CodeInvalidRequest)

	// A line that is not JSON at all cannot be framed into a request, so the peer can only
	// answer with id 0: the request's id is not trustworthy from a line that did not parse.
	line, err := s.exchange(t, []byte(`{"protocol":"llm-catalog.provider.v1","id":34,"method":"search","params":{`+"\n"))
	if err != nil {
		t.Fatalf("conformance: search with truncated JSON params: exchange: %v", err)
	}
	var broken Response
	if err := json.Unmarshal(line, &broken); err != nil {
		t.Fatalf("conformance: a broken request line must be answered, got %q", truncateForLog(line))
	}
	expectErrorCode(t, "search with truncated JSON params", broken, CodeInvalidRequest)
}

func (s Suite) checkRejectsForeignProtocol(t *testing.T) {
	resp := s.call(t, Request{Protocol: "some-other.protocol.v9", ID: 41, Method: MethodDescribe})
	expectErrorCode(t, "foreign protocol version", resp, CodeInvalidRequest)
}

func (s Suite) checkRejectsOversizedLine(t *testing.T) {
	// One byte over the cap, terminated so the peer can see where the line ends. The peer
	// must refuse it: answering with data would mean it silently truncated or buffered past
	// its own limit.
	payload := make([]byte, MaxLineBytes+64)
	for i := range payload {
		payload[i] = 'x'
	}
	payload[len(payload)-1] = '\n'

	line, err := s.exchange(t, payload)
	if err != nil {
		// Closing the connection is an acceptable refusal: the framing is unrecoverable.
		return
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("conformance: oversized line: peer answered with non-JSON %q instead of refusing", truncateForLog(line))
	}
	if resp.Error == nil {
		t.Fatalf("conformance: oversized line was accepted; the peer answered with a result: %s", truncateForLog(resp.Result))
	}
	switch resp.Error.Code {
	case CodeProtocolViolation, CodeInvalidRequest:
	default:
		t.Fatalf("conformance: oversized line: peer answered with code %q, want %q or %q", resp.Error.Code, CodeProtocolViolation, CodeInvalidRequest)
	}
}

func (s Suite) checkClientRejectsIDMismatch(t *testing.T) {
	// A host that answers one id late — the classic symptom of a desynchronised stream.
	dial := hostileHost(t, func(conn net.Conn, req Request) {
		body, err := encodeLine(Response{ID: req.ID + 1, Result: json.RawMessage(`{"candidates":[]}`)})
		if err != nil {
			return
		}
		_, _ = conn.Write(body)
	})

	c, err := NewClient("hostile-id-mismatch", WithDialer(dial), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("conformance: NewClient against a mismatching host: %v", err)
	}
	ctx, cancel := s.ctx()
	defer cancel()
	if _, err := c.Search(ctx, s.Fixtures.SearchQuery); !errors.Is(err, ErrProtocolViolation) {
		t.Fatalf("conformance: a response with the wrong id returned %v, want ErrProtocolViolation", err)
	}
}

func (s Suite) checkClientRejectsOversizedResponse(t *testing.T) {
	dial := hostileHost(t, func(conn net.Conn, _ Request) {
		huge := make([]byte, MaxLineBytes+1)
		for i := range huge {
			huge[i] = 'x'
		}
		huge[len(huge)-1] = '\n'
		_, _ = conn.Write(huge)
	})

	c, err := NewClient("hostile-oversized", WithDialer(dial), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("conformance: NewClient against an oversized-line host: %v", err)
	}
	ctx, cancel := s.ctx()
	defer cancel()
	if _, err := c.Search(ctx, s.Fixtures.SearchQuery); !errors.Is(err, ErrProtocolViolation) {
		t.Fatalf("conformance: an oversized response returned %v, want ErrProtocolViolation", err)
	}
	// Health is not an error-returning method, so it must report the violation in Reason
	// rather than pretend the provider is fine.
	if h := c.Health(ctx); h.State != provider.HealthDegraded || h.Reason == "" {
		t.Fatalf("conformance: health of an oversized-response host is %q (reason %q), want %q with a reason", h.State, h.Reason, provider.HealthDegraded)
	}
}

func (s Suite) checkClientBoundsHungCall(t *testing.T) {
	// A host that reads the request and never answers: the shape of a wedged process. It holds
	// the connection until the client gives up and closes it, so the handler cannot outlive
	// the test.
	dial := hostileHost(t, func(conn net.Conn, _ Request) {
		_, _ = io.Copy(io.Discard, conn)
	})

	budget := 250 * time.Millisecond
	c, err := NewClient("hanging", WithDialer(dial), WithTimeout(budget))
	if err != nil {
		t.Fatalf("conformance: NewClient against a hanging host: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	candidates, err := c.Search(ctx, s.Fixtures.SearchQuery)
	elapsed := time.Since(start)

	if elapsed > 10*budget {
		t.Fatalf("conformance: a hung call took %v, budget was %v", elapsed, budget)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("conformance: a hung call returned %v, want context.DeadlineExceeded", err)
	}
	if candidates != nil {
		t.Fatalf("conformance: a timed-out call returned %d candidates; it must return nothing rather than fabricate", len(candidates))
	}
}

func (s Suite) checkClientFailsOnAbsentSocket(t *testing.T) {
	missing := filepath.Join(shortSocketDir(t), "absent.sock")
	if _, err := NewClient(missing); err == nil {
		t.Fatalf("conformance: NewClient on an absent socket %q returned no error", missing)
	}
}

// hostileHost runs an in-process socket server that answers MethodDescribe correctly — a
// client cannot even exist without a manifest — and hands every other request to misbehave.
//
// It exists so the suite can test the client against a provider that breaks the rules: no real
// provider should ever behave this way, and a subprocess would have to be written to break
// them before the refusal could be tested at all.
func hostileHost(t *testing.T, misbehave func(conn net.Conn, req Request)) DialFunc {
	t.Helper()
	path := filepath.Join(shortSocketDir(t), "hostile.sock")

	// Precomputed outside the accept goroutine: t.Fatalf is not safe off the test goroutine.
	manifestResult, err := json.Marshal(Manifest{
		ID:           "hostile",
		Name:         "Hostile Host",
		Version:      "1.0.0",
		Kind:         string(provider.KindMetadata),
		Capabilities: []string{string(provider.CapSearch)},
		Protocol:     ProtocolVersion,
	})
	if err != nil {
		t.Fatalf("conformance: encode hostile manifest: %v", err)
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("conformance: listen on %q: %v", path, err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
				line, err := readBoundedLine(bufio.NewReader(conn), MaxLineBytes)
				if err != nil {
					return
				}
				var req Request
				if err := json.Unmarshal(line, &req); err != nil {
					return
				}
				if req.Method == MethodDescribe {
					body, err := encodeLine(Response{ID: req.ID, Result: manifestResult})
					if err != nil {
						return
					}
					_, _ = conn.Write(body)
					return
				}
				misbehave(conn, req)
			}()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })

	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}
}

// shortSocketDir returns a fresh directory whose path is short enough for a Unix socket.
//
// The usual temporary directory on this host is long enough that a nested t.TempDir() path
// can approach the 108-byte sun_path limit; a short name keeps the socket bindable without
// making every test reason about path length.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "llmpl")
	if err != nil {
		t.Fatalf("conformance: create temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// mustRawJSON marshals v for the Params field of a hand-built request.
func mustRawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("conformance: encode %T: %v", v, err)
	}
	return raw
}

// truncateForLog keeps a failure message readable when a peer sent a huge body.
func truncateForLog(b []byte) string {
	const max = 200
	if len(b) > max {
		return fmt.Sprintf("%.200s… (%d bytes)", b, len(b))
	}
	return string(b)
}
