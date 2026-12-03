package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"llm-catalog/pkg/provider"
)

// TestMain removes the compiled test plugin once every test has run.
func TestMain(m *testing.M) {
	flag.Parse()
	code := m.Run()
	if builtPluginDir != "" {
		_ = os.RemoveAll(builtPluginDir)
	}
	os.Exit(code)
}

var (
	buildOnce      sync.Once
	builtPlugin    string
	builtPluginDir string
	buildErr       error
)

// pluginBinary compiles pkg/plugin/testdata/plugin once per test run and returns its path.
//
// The tests need a real process on a real socket, and building the example is also the check
// that a plugin author can copy it and get a working binary. It is compiled without -race:
// the point is a normal provider, and the test binary itself carries the race detector for
// everything the client does with it.
func pluginBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "llmplbin")
		if err != nil {
			buildErr = fmt.Errorf("create build dir: %w", err)
			return
		}
		builtPluginDir = dir
		bin := filepath.Join(dir, "plugin")
		cmd := exec.Command("go", "build", "-o", bin, "./testdata/plugin")
		out, err := cmd.CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("go build ./testdata/plugin: %w\n%s", err, out)
			return
		}
		builtPlugin = bin
	})
	if buildErr != nil {
		t.Fatalf("build test plugin: %v", buildErr)
	}
	return builtPlugin
}

// syncBuffer collects a child process's output without racing the goroutine that fills it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// providerProcess is a running plugin binary.
type providerProcess struct {
	socketPath string
}

// startProviderProcess runs the plugin binary in the given mode and waits until its socket
// accepts a connection.
//
// Readiness is proven by dialling, not by waiting for the "ready" line: a connection that is
// accepted is the only evidence that the process reached its protocol loop.
func startProviderProcess(t *testing.T, mode string) *providerProcess {
	t.Helper()
	bin := pluginBinary(t)
	socketPath := filepath.Join(shortSocketDir(t), "plugin.sock")

	out := &syncBuffer{}
	cmd := exec.Command(bin, "-socket", socketPath, "-mode", mode)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start plugin %q: %v", mode, err)
	}

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process == nil {
			return
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-waited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-waited
		}
		if t.Failed() {
			t.Logf("plugin %q output:\n%s", mode, out.String())
		}
	})

	deadline := time.Now().Add(60 * time.Second)
	for {
		conn, err := net.Dial("unix", socketPath)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("plugin %q never listened on %q: %v\noutput:\n%s", mode, socketPath, err, out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	return &providerProcess{socketPath: socketPath}
}

// scriptedHost is an in-process host whose answers are supplied per request.
//
// It lets the client be tested against a peer that breaks a rule on purpose — a wrong id, a
// truncated body, an oversized line — without inventing a subprocess for every violation.
func scriptedHost(t *testing.T, respond func(req Request) []byte) DialFunc {
	t.Helper()
	path := filepath.Join(shortSocketDir(t), "scripted.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen on %q: %v", path, err)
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
				r := bufio.NewReader(conn)
				for {
					line, err := readBoundedLine(r, MaxLineBytes)
					if err != nil {
						return
					}
					var req Request
					if err := json.Unmarshal(line, &req); err != nil {
						return
					}
					reply := respond(req)
					if len(reply) == 0 {
						return
					}
					if _, err := conn.Write(reply); err != nil {
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}
}

// scriptedManifest is the manifest a scripted host reports: every capability the transport can
// carry, so a capability refusal is never the reason a test passes.
var scriptedManifest = Manifest{
	ID:           "scripted",
	Name:         "Scripted Host",
	Version:      "2.0.0",
	Kind:         string(provider.KindMetadata),
	Capabilities: []string{string(provider.CapSearch), string(provider.CapDetails), string(provider.CapAvailability), string(provider.CapArtwork)},
	Protocol:     ProtocolVersion,
}

// manifestLine renders a manifest response for the given request id.
func manifestLine(id uint64, m Manifest) ([]byte, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return encodeLine(Response{ID: id, Result: raw})
}

// scriptedClient builds a client whose describe is answered correctly and whose other calls are
// answered by respond.
func scriptedClient(t *testing.T, manifest Manifest, respond func(req Request) []byte) *Client {
	t.Helper()
	dial := scriptedHost(t, func(req Request) []byte {
		if req.Method == MethodDescribe {
			line, err := manifestLine(req.ID, manifest)
			if err != nil {
				return nil
			}
			return line
		}
		return respond(req)
	})
	c, err := NewClient("scripted", WithDialer(dial), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("NewClient against the scripted host: %v", err)
	}
	return c
}

func TestNewClientRequiresSocketPath(t *testing.T) {
	if _, err := NewClient(""); err == nil {
		t.Fatal("NewClient with no socket path must fail")
	}
}

func TestNewClientRequiresPositiveTimeout(t *testing.T) {
	if _, err := NewClient("/nonexistent.sock", WithTimeout(0)); err == nil {
		t.Fatal("a zero timeout must be refused instead of making every call fail later")
	}
	if _, err := NewClient("/nonexistent.sock", WithTimeout(-time.Second)); err == nil {
		t.Fatal("a negative timeout must be refused")
	}
}

func TestNewClientFailsOnAbsentSocket(t *testing.T) {
	missing := filepath.Join(shortSocketDir(t), "absent.sock")
	c, err := NewClient(missing, WithTimeout(time.Second))
	if err == nil {
		t.Fatalf("NewClient on an absent socket returned a client: %+v", c)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("the error must name the socket it could not reach: %v", err)
	}
}

func TestNewClientRejectsInvalidManifest(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{name: "no id", mutate: func(m *Manifest) { m.ID = "" }},
		{name: "foreign protocol", mutate: func(m *Manifest) { m.Protocol = "v0" }},
		{name: "chat cannot travel", mutate: func(m *Manifest) { m.Capabilities = []string{string(provider.CapChat)} }},
		{name: "unknown capability", mutate: func(m *Manifest) { m.Capabilities = []string{"telepathy"} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := scriptedManifest
			m.Capabilities = append([]string{}, scriptedManifest.Capabilities...)
			tc.mutate(&m)

			dial := scriptedHost(t, func(req Request) []byte {
				line, err := manifestLine(req.ID, m)
				if err != nil {
					return nil
				}
				return line
			})
			if _, err := NewClient("bad-manifest", WithDialer(dial), WithTimeout(5*time.Second)); !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("NewClient on an invalid manifest returned %v, want ErrInvalidManifest", err)
			}
		})
	}
}

func TestClientRejectsProtocolViolations(t *testing.T) {
	// Built outside the subtest closures: an oversized response is expensive to allocate.
	huge := make([]byte, MaxLineBytes+1)
	for i := range huge {
		huge[i] = 'z'
	}
	huge[len(huge)-1] = '\n'

	tests := []struct {
		name    string
		respond func(req Request) []byte
	}{
		{
			name: "id does not match the request",
			respond: func(req Request) []byte {
				return []byte(fmt.Sprintf(`{"id":%d,"result":{"candidates":[]}}`+"\n", req.ID+1))
			},
		},
		{
			name:    "response is not JSON",
			respond: func(Request) []byte { return []byte("{this is not json\n") },
		},
		{
			name: "result and error together",
			respond: func(req Request) []byte {
				return []byte(fmt.Sprintf(`{"id":%d,"result":{"candidates":[]},"error":{"code":"internal","message":"both"}}`+"\n", req.ID))
			},
		},
		{
			name: "neither result nor error",
			respond: func(req Request) []byte {
				return []byte(fmt.Sprintf(`{"id":%d}`+"\n", req.ID))
			},
		},
		{
			name: "error without a code",
			respond: func(req Request) []byte {
				return []byte(fmt.Sprintf(`{"id":%d,"error":{"message":"no code"}}`+"\n", req.ID))
			},
		},
		{
			name:    "response line exceeds the cap",
			respond: func(Request) []byte { return huge },
		},
		{
			name: "result does not match the method's shape",
			respond: func(req Request) []byte {
				return []byte(fmt.Sprintf(`{"id":%d,"result":{"candidates":"not-a-list"}}`+"\n", req.ID))
			},
		},
		{
			name:    "no response at all",
			respond: func(Request) []byte { return nil },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedClient(t, scriptedManifest, tc.respond)
			candidates, err := c.Search(context.Background(), provider.Query{Title: "matrix"})
			if !errors.Is(err, ErrProtocolViolation) {
				t.Fatalf("want ErrProtocolViolation, got %v", err)
			}
			if candidates != nil {
				t.Fatalf("a protocol violation returned %d candidates; it must return nothing", len(candidates))
			}
		})
	}
}

func TestClientMapsRemoteErrors(t *testing.T) {
	t.Run("internal stays a remote error", func(t *testing.T) {
		c := scriptedClient(t, scriptedManifest, func(req Request) []byte {
			line, err := encodeLine(errorResponse(req.ID, CodeInternal, "upstream exploded"))
			if err != nil {
				return nil
			}
			return line
		})
		_, err := c.Search(context.Background(), provider.Query{Title: "matrix"})
		var re *RemoteError
		if !errors.As(err, &re) {
			t.Fatalf("want a RemoteError, got %v", err)
		}
		if re.Code != CodeInternal || re.ProviderID != "scripted" || re.Method != MethodSearch {
			t.Fatalf("RemoteError lost its context: %+v", re)
		}
		if !strings.Contains(err.Error(), "upstream exploded") {
			t.Fatalf("RemoteError must carry the provider's message: %v", err)
		}
		if errors.Is(err, ErrProtocolViolation) {
			t.Fatalf("a well-formed error response is not a protocol violation: %v", err)
		}
	})

	t.Run("unsupported is provider.ErrUnsupported", func(t *testing.T) {
		c := scriptedClient(t, scriptedManifest, func(req Request) []byte {
			line, err := encodeLine(errorResponse(req.ID, CodeUnsupported, "not for that kind of id"))
			if err != nil {
				return nil
			}
			return line
		})
		_, err := c.Search(context.Background(), provider.Query{Title: "matrix"})
		if !errors.Is(err, provider.ErrUnsupported) {
			t.Fatalf("want provider.ErrUnsupported, got %v", err)
		}
		var re *RemoteError
		if !errors.As(err, &re) || re.Code != CodeUnsupported {
			t.Fatalf("the code must survive: %v", err)
		}
	})

	t.Run("not_found is a healthy empty result", func(t *testing.T) {
		respond := func(req Request) []byte {
			line, err := encodeLine(errorResponse(req.ID, CodeNotFound, "never heard of it"))
			if err != nil {
				return nil
			}
			return line
		}
		c := scriptedClient(t, scriptedManifest, respond)
		ctx := context.Background()

		candidates, err := c.Search(ctx, provider.Query{Title: "nothing"})
		if err != nil || len(candidates) != 0 {
			t.Fatalf("search not_found must be an empty result, got %v / %v", candidates, err)
		}
		rec, err := c.Details(ctx, provider.Ref{TMDBID: 1})
		if err != nil || rec != nil {
			t.Fatalf("details not_found must be a nil record and no error, got %+v / %v", rec, err)
		}
		offers, err := c.Availability(ctx, provider.Ref{TMDBID: 1})
		if err != nil || len(offers) != 0 {
			t.Fatalf("availability not_found must be an empty list, got %v / %v", offers, err)
		}
		art, err := c.Artwork(ctx, provider.Ref{TMDBID: 1})
		if err != nil || len(art) != 0 {
			t.Fatalf("artwork not_found must be an empty list, got %v / %v", art, err)
		}
	})
}

func TestClientRefusesUndeclaredCapabilityWithoutDialling(t *testing.T) {
	// A manifest that declares search only: the other three capabilities must be refused
	// before any socket is touched, so a provider is never asked for work it did not promise.
	searchOnly := scriptedManifest
	searchOnly.Capabilities = []string{string(provider.CapSearch)}

	var dials atomic.Int32
	inner := scriptedHost(t, func(req Request) []byte {
		if req.Method == MethodDescribe {
			line, err := manifestLine(req.ID, searchOnly)
			if err != nil {
				return nil
			}
			return line
		}
		line, err := encodeLine(Response{ID: req.ID, Result: json.RawMessage(`{}`)})
		if err != nil {
			return nil
		}
		return line
	})
	counting := func(ctx context.Context, network, address string) (net.Conn, error) {
		dials.Add(1)
		return inner(ctx, network, address)
	}

	c, err := NewClient("search-only", WithDialer(counting), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if got := c.Capabilities(); len(got) != 1 || got[0] != provider.CapSearch {
		t.Fatalf("capabilities must mirror the manifest, got %v", got)
	}

	dials.Store(0)
	ctx := context.Background()
	checks := map[string]error{}
	_, checks["details"] = c.Details(ctx, provider.Ref{TMDBID: 1})
	_, checks["availability"] = c.Availability(ctx, provider.Ref{TMDBID: 1})
	_, checks["artwork"] = c.Artwork(ctx, provider.Ref{TMDBID: 1})
	for name, err := range checks {
		if !errors.Is(err, provider.ErrUnsupported) {
			t.Fatalf("%s: want provider.ErrUnsupported, got %v", name, err)
		}
		var ue *UnsupportedError
		if !errors.As(err, &ue) || ue.ProviderID != "scripted" {
			t.Fatalf("%s: the refusal must name the provider by its manifest id: %v", name, err)
		}
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("an undeclared capability dialled the provider %d times; it must be refused locally", n)
	}
}

func TestClientHealthMapping(t *testing.T) {
	healthReply := func(res HealthResult) func(Request) []byte {
		return func(req Request) []byte {
			line, err := encodeLine(Response{ID: req.ID, Result: mustJSON(res)})
			if err != nil {
				return nil
			}
			return line
		}
	}

	tests := []struct {
		name       string
		res        HealthResult
		wantState  provider.HealthState
		wantInReas string
		wantUsable bool
		wantRetry  bool
	}{
		{name: "healthy", res: HealthResult{State: "healthy"}, wantState: provider.HealthHealthy, wantUsable: true},
		{
			name: "degraded carries its reason", res: HealthResult{State: "degraded", Reason: "upstream 500s"},
			wantState: provider.HealthDegraded, wantInReas: "upstream 500s", wantUsable: true,
		},
		{
			name: "auth failure is not usable", res: HealthResult{State: "auth_failed", Reason: "key rejected"},
			wantState: provider.HealthAuthFailed, wantInReas: "key rejected",
		},
		{
			name: "cooling down parses retry_after", res: HealthResult{State: "cooling_down", RetryAfter: "2030-01-02T03:04:05Z"},
			wantState: provider.HealthCoolingDown, wantRetry: true,
		},
		{
			name: "unknown state is reported as unknown", res: HealthResult{State: "banana", Reason: "ripe"},
			wantState: provider.HealthUnknown, wantInReas: "banana", wantUsable: true,
		},
		{
			name: "unparseable retry_after is named", res: HealthResult{State: "cooling_down", RetryAfter: "whenever"},
			wantState: provider.HealthCoolingDown, wantInReas: "unparseable",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedClient(t, scriptedManifest, healthReply(tc.res))
			h := c.Health(context.Background())
			if h.State != tc.wantState {
				t.Fatalf("state is %q, want %q", h.State, tc.wantState)
			}
			if tc.wantInReas != "" && !strings.Contains(h.Reason, tc.wantInReas) {
				t.Fatalf("reason %q does not mention %q", h.Reason, tc.wantInReas)
			}
			if h.Usable() != tc.wantUsable {
				t.Fatalf("Usable() is %v, want %v (state %q, reason %q)", h.Usable(), tc.wantUsable, h.State, h.Reason)
			}
			if tc.wantRetry && h.RetryAfter.IsZero() {
				t.Fatal("retry_after was dropped")
			}
		})
	}

	t.Run("a silent host is degraded with a reason", func(t *testing.T) {
		c := scriptedClient(t, scriptedManifest, func(Request) []byte { return nil })
		h := c.Health(context.Background())
		if h.State != provider.HealthDegraded {
			t.Fatalf("state is %q, want %q", h.State, provider.HealthDegraded)
		}
		if h.Reason == "" {
			t.Fatal("a degraded provider must say why")
		}
	})
}

func TestClientCancellationAbortsCall(t *testing.T) {
	// The host answers describe, then holds every other call open.
	dial := hostileHost(t, func(conn net.Conn, _ Request) {
		_, _ = bufio.NewReader(conn).ReadByte()
	})
	c, err := NewClient("cancellable", WithDialer(dial), WithTimeout(time.Minute))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err = c.Search(ctx, provider.Query{Title: "matrix"})
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("cancellation took %v; it must not wait for the %v timeout", elapsed, time.Minute)
	}
}

func TestDescribeRefreshesIdentity(t *testing.T) {
	var version atomic.Value
	version.Store("1.0.0")
	dial := scriptedHost(t, func(req Request) []byte {
		if req.Method != MethodDescribe {
			return nil
		}
		m := scriptedManifest
		m.Version = version.Load().(string)
		line, err := manifestLine(req.ID, m)
		if err != nil {
			return nil
		}
		return line
	})

	c, err := NewClient("refreshable", WithDialer(dial), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if got := c.Identity().Version; got != "1.0.0" {
		t.Fatalf("initial version is %q", got)
	}
	version.Store("1.1.0")
	if _, err := c.Describe(context.Background()); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if got := c.Identity().Version; got != "1.1.0" {
		t.Fatalf("an in-place upgrade must be visible after Describe, got %q", got)
	}
}

// TestSubprocessProviderPassesConformance is the independent test for the whole workstream: a
// real plugin binary, a real Unix socket, and the same suite the in-process reference host must
// pass.
func TestSubprocessProviderPassesConformance(t *testing.T) {
	proc := startProviderProcess(t, "serve")
	Suite{
		SocketPath: proc.socketPath,
		Fixtures:   ReferenceFixtures(),
		Timeout:    10 * time.Second,
	}.Run(t)
}

// TestStalledPluginIsBoundedByTimeout proves a provider that wedges after startup cannot stall
// its caller: the call returns on the client's budget, no data is invented, and the next call
// is bounded too.
func TestStalledPluginIsBoundedByTimeout(t *testing.T) {
	proc := startProviderProcess(t, "stall")

	budget := 400 * time.Millisecond
	c, err := NewClient(proc.socketPath, WithTimeout(budget))
	if err != nil {
		t.Fatalf("describe must still be answered in stall mode: %v", err)
	}
	if got := c.Identity().ID; got != "reference" {
		t.Fatalf("manifest from the subprocess has id %q", got)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		start := time.Now()
		candidates, err := c.Search(ctx, provider.Query{Title: "matrix"})
		elapsed := time.Since(start)
		cancel()

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("attempt %d: a stalled call returned %v, want context.DeadlineExceeded", attempt, err)
		}
		if candidates != nil {
			t.Fatalf("attempt %d: a timed-out call returned %d candidates; it must return nothing", attempt, len(candidates))
		}
		if elapsed > 10*budget {
			t.Fatalf("attempt %d: a stalled call took %v, budget was %v", attempt, elapsed, budget)
		}
	}
}

// TestDeadPluginFailsConstruction proves a plugin that never answers the manifest is refused at
// construction rather than registered with an invented identity.
func TestDeadPluginFailsConstruction(t *testing.T) {
	proc := startProviderProcess(t, "hang")

	start := time.Now()
	c, err := NewClient(proc.socketPath, WithTimeout(300*time.Millisecond))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("NewClient on a silent plugin returned a client with identity %+v", c.Identity())
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("construction against a silent plugin took %v", elapsed)
	}
}

// mustJSON marshals for a scripted reply. It panics rather than taking a *testing.T so it can
// be called from a host goroutine without touching the test's error paths.
func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
