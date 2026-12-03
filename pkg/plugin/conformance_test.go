package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-catalog/pkg/provider"
)

// testHost is the reference host running in this process on a real Unix socket.
type testHost struct {
	Path string

	cancel  context.CancelFunc
	done    chan error
	once    sync.Once
	stopErr error
}

// newTestHost starts Serve on a fresh socket and registers a cleanup that stops it.
//
// The host runs in a goroutine, not in a fake: the framing, the deadlines and the shutdown
// path are the ones a plugin author gets, so a conformance pass against it means something.
func newTestHost(t *testing.T, impl Impl) *testHost {
	t.Helper()
	path := filepath.Join(shortSocketDir(t), "host.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen on %q: %v", path, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	h := &testHost{Path: path, cancel: cancel, done: make(chan error, 1)}
	go func() { h.done <- Serve(ctx, ln, impl) }()
	t.Cleanup(func() {
		if err := h.stop(); err != nil {
			t.Errorf("stopping the in-process host: %v", err)
		}
	})
	return h
}

// stop cancels the host and waits for Serve to return. It is safe to call more than once.
func (h *testHost) stop() error {
	h.once.Do(func() {
		h.cancel()
		select {
		case h.stopErr = <-h.done:
		case <-time.After(15 * time.Second):
			h.stopErr = errors.New("Serve did not return after its context was cancelled")
		}
	})
	return h.stopErr
}

// dial opens a client connection to the host for raw-protocol assertions.
func (h *testHost) dial(t *testing.T) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("unix", h.Path)
	if err != nil {
		t.Fatalf("dial %q: %v", h.Path, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	return conn, bufio.NewReader(conn)
}

// exchangeOn sends one request on an existing connection and returns the response.
//
// It is used where the test is about the connection, not the call: a panic-recovery test must
// prove the same connection keeps working afterwards.
func exchangeOn(t *testing.T, conn net.Conn, r *bufio.Reader, req Request) Response {
	t.Helper()
	line, err := encodeLine(req)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	if _, err := conn.Write(line); err != nil {
		t.Fatalf("write request: %v", err)
	}
	respLine, err := readBoundedLine(r, MaxLineBytes)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var resp Response
	if err := json.Unmarshal(respLine, &resp); err != nil {
		t.Fatalf("response is not JSON: %v (%q)", err, respLine)
	}
	return resp
}

// stubImpl starts from the reference provider and overrides only what a test changes, so each
// test states one deviation instead of reimplementing the plugin.
type stubImpl struct {
	ReferenceProvider

	manifest     *Manifest
	health       *provider.Health
	search       func(context.Context, provider.Query) ([]provider.Candidate, error)
	details      func(context.Context, provider.Ref) (*provider.Record, error)
	availability func(context.Context, provider.Ref) ([]provider.Availability, error)
	artwork      func(context.Context, provider.Ref) ([]provider.Artwork, error)
}

func (s stubImpl) Describe() Manifest {
	if s.manifest != nil {
		return *s.manifest
	}
	return s.ReferenceProvider.Describe()
}

func (s stubImpl) Health(ctx context.Context) provider.Health {
	if s.health != nil {
		return *s.health
	}
	return s.ReferenceProvider.Health(ctx)
}

func (s stubImpl) Search(ctx context.Context, q provider.Query) ([]provider.Candidate, error) {
	if s.search != nil {
		return s.search(ctx, q)
	}
	return s.ReferenceProvider.Search(ctx, q)
}

func (s stubImpl) Details(ctx context.Context, ref provider.Ref) (*provider.Record, error) {
	if s.details != nil {
		return s.details(ctx, ref)
	}
	return s.ReferenceProvider.Details(ctx, ref)
}

func (s stubImpl) Availability(ctx context.Context, ref provider.Ref) ([]provider.Availability, error) {
	if s.availability != nil {
		return s.availability(ctx, ref)
	}
	return s.ReferenceProvider.Availability(ctx, ref)
}

func (s stubImpl) Artwork(ctx context.Context, ref provider.Ref) ([]provider.Artwork, error) {
	if s.artwork != nil {
		return s.artwork(ctx, ref)
	}
	return s.ReferenceProvider.Artwork(ctx, ref)
}

// TestConformanceSuiteAgainstInProcessReferenceHost is the in-process half of the conformance
// requirement: the reference host, the reference fixtures, every case.
func TestConformanceSuiteAgainstInProcessReferenceHost(t *testing.T) {
	host := newTestHost(t, ReferenceProvider{})
	Suite{
		SocketPath: host.Path,
		Fixtures:   ReferenceFixtures(),
		Timeout:    10 * time.Second,
	}.Run(t)
}

func TestConformanceFixturesAreRequired(t *testing.T) {
	// The suite must refuse to run without fixtures instead of skipping the data-dependent
	// cases, which would let an unusable provider pass for the wrong reason.
	if err := (Fixtures{}).validate(); err == nil {
		t.Fatal("empty fixtures must be rejected")
	} else if !strings.Contains(err.Error(), "SearchQuery") {
		t.Fatalf("the rejection must name the first missing fixture, got %v", err)
	}
	if err := ReferenceFixtures().validate(); err != nil {
		t.Fatalf("the reference fixtures must be valid: %v", err)
	}

	// Partial fixtures must be refused too: the suite needs all four anchors.
	partial := ReferenceFixtures()
	partial.MissingRef = provider.Ref{}
	if err := partial.validate(); err == nil || !strings.Contains(err.Error(), "MissingRef") {
		t.Fatalf("a partial fixture set must name the missing anchor, got %v", err)
	}
}

func TestServeShutsDownOnContextCancel(t *testing.T) {
	host := newTestHost(t, ReferenceProvider{})

	// Prove it is serving before the shutdown assertion.
	conn, r := host.dial(t)
	resp := exchangeOn(t, conn, r, Request{Protocol: ProtocolVersion, ID: 1, Method: MethodDescribe})
	if resp.Error != nil {
		t.Fatalf("describe failed: %+v", resp.Error)
	}
	_ = conn.Close()

	if err := host.stop(); err != nil {
		t.Fatalf("Serve must return nil when its context is cancelled, got %v", err)
	}
	if _, err := net.Dial("unix", host.Path); err == nil {
		t.Fatal("the listener must be closed after shutdown")
	}
}

func TestServeRejectsInvalidSetup(t *testing.T) {
	t.Run("nil context", func(t *testing.T) {
		path := filepath.Join(shortSocketDir(t), "nilsctx.sock")
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		if err := Serve(nil, ln, ReferenceProvider{}); err == nil { //nolint:staticcheck // nil is the point
			t.Fatal("Serve with a nil context must fail")
		}
	})

	t.Run("nil listener", func(t *testing.T) {
		if err := Serve(context.Background(), nil, ReferenceProvider{}); err == nil {
			t.Fatal("Serve with a nil listener must fail")
		}
	})

	t.Run("nil implementation", func(t *testing.T) {
		path := filepath.Join(shortSocketDir(t), "nilimpl.sock")
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		if err := Serve(context.Background(), ln, nil); err == nil {
			t.Fatal("Serve with a nil implementation must fail")
		}
	})
}

func TestServeRefusesInvalidManifest(t *testing.T) {
	bad := ReferenceProvider{}.Describe()
	bad.ID = "" // a provider with no id cannot be registered, so it must not be served

	path := filepath.Join(shortSocketDir(t), "badmanifest.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	err = Serve(context.Background(), ln, stubImpl{manifest: &bad})
	if !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("want ErrInvalidManifest, got %v", err)
	}
	if _, err := net.Dial("unix", path); err == nil {
		t.Fatal("a host that refused its own manifest must close the listener")
	}
}

func TestServePublishesProtocolForGoAuthors(t *testing.T) {
	// A Go author who forgets the protocol string still gets a working host: Serve supplies the
	// one protocol it speaks. Anything else about the manifest stays their responsibility.
	m := ReferenceProvider{}.Describe()
	m.Protocol = ""
	host := newTestHost(t, stubImpl{manifest: &m})

	client, err := NewClient(host.Path, WithTimeout(10*time.Second))
	if err != nil {
		t.Fatalf("NewClient against a host whose manifest omitted the protocol: %v", err)
	}
	if got := client.Identity().ID; got != "reference" {
		t.Fatalf("identity id is %q", got)
	}
}

func TestServeRecoversFromPanickingImpl(t *testing.T) {
	host := newTestHost(t, stubImpl{
		search: func(context.Context, provider.Query) ([]provider.Candidate, error) {
			panic("provider blew up")
		},
	})

	conn, r := host.dial(t)
	resp := exchangeOn(t, conn, r, Request{
		Protocol: ProtocolVersion,
		ID:       77,
		Method:   MethodSearch,
		Params:   json.RawMessage(`{"query":{"title":"matrix"}}`),
	})
	if resp.ID != 77 {
		t.Fatalf("a panic must still echo the request id, got %d", resp.ID)
	}
	if resp.Error == nil || resp.Error.Code != CodeInternal {
		t.Fatalf("a panic must become an internal error, got %+v", resp)
	}
	if !strings.Contains(resp.Error.Message, "provider blew up") {
		t.Fatalf("the panic message must reach the caller so it can be fixed: %q", resp.Error.Message)
	}

	// The connection and the host must both survive: one bad provider must not take the
	// protocol loop with it.
	resp = exchangeOn(t, conn, r, Request{Protocol: ProtocolVersion, ID: 78, Method: MethodDescribe})
	if resp.Error != nil {
		t.Fatalf("the host stopped answering after a panic: %+v", resp.Error)
	}
}

func TestServeRejectsUndeclaredCapability(t *testing.T) {
	detailsOnly := ReferenceProvider{}.Describe()
	detailsOnly.Capabilities = []string{string(provider.CapDetails)}
	host := newTestHost(t, stubImpl{manifest: &detailsOnly})

	conn, r := host.dial(t)
	resp := exchangeOn(t, conn, r, Request{
		Protocol: ProtocolVersion, ID: 1, Method: MethodSearch,
		Params: json.RawMessage(`{"query":{"title":"matrix"}}`),
	})
	expectErrorCode(t, "search on a details-only provider", resp, CodeUnsupported)

	resp = exchangeOn(t, conn, r, Request{
		Protocol: ProtocolVersion, ID: 2, Method: MethodDetails,
		Params: json.RawMessage(`{"ref":{"tmdb_id":603}}`),
	})
	if resp.Error != nil {
		t.Fatalf("a declared capability must still work: %+v", resp.Error)
	}
}

func TestServeMapsImplErrors(t *testing.T) {
	t.Run("not found from an error", func(t *testing.T) {
		host := newTestHost(t, stubImpl{
			search: func(context.Context, provider.Query) ([]provider.Candidate, error) {
				return nil, ErrNotFound
			},
		})
		conn, r := host.dial(t)
		resp := exchangeOn(t, conn, r, Request{
			Protocol: ProtocolVersion, ID: 1, Method: MethodSearch,
			Params: json.RawMessage(`{"query":{"title":"matrix"}}`),
		})
		expectErrorCode(t, "search reporting ErrNotFound", resp, CodeNotFound)
	})

	t.Run("not found from a nil record", func(t *testing.T) {
		host := newTestHost(t, stubImpl{
			details: func(context.Context, provider.Ref) (*provider.Record, error) { return nil, nil },
		})
		conn, r := host.dial(t)
		resp := exchangeOn(t, conn, r, Request{
			Protocol: ProtocolVersion, ID: 1, Method: MethodDetails,
			Params: json.RawMessage(`{"ref":{"tmdb_id":603}}`),
		})
		expectErrorCode(t, "details returning no record", resp, CodeNotFound)
	})

	t.Run("unsupported from an error", func(t *testing.T) {
		host := newTestHost(t, stubImpl{
			availability: func(context.Context, provider.Ref) ([]provider.Availability, error) {
				return nil, provider.ErrUnsupported
			},
		})
		conn, r := host.dial(t)
		resp := exchangeOn(t, conn, r, Request{
			Protocol: ProtocolVersion, ID: 1, Method: MethodAvailability,
			Params: json.RawMessage(`{"ref":{"tmdb_id":603}}`),
		})
		expectErrorCode(t, "availability returning provider.ErrUnsupported", resp, CodeUnsupported)
	})

	t.Run("ordinary failure becomes internal", func(t *testing.T) {
		host := newTestHost(t, stubImpl{
			artwork: func(context.Context, provider.Ref) ([]provider.Artwork, error) {
				return nil, errors.New("disk on fire")
			},
		})
		conn, r := host.dial(t)
		resp := exchangeOn(t, conn, r, Request{
			Protocol: ProtocolVersion, ID: 1, Method: MethodArtwork,
			Params: json.RawMessage(`{"ref":{"tmdb_id":603}}`),
		})
		expectErrorCode(t, "artwork returning a plain error", resp, CodeInternal)
		if !strings.Contains(resp.Error.Message, "disk on fire") {
			t.Fatalf("the provider's message must not be swallowed: %q", resp.Error.Message)
		}
	})
}

func TestServeClosesConnectionAfterProtocolViolation(t *testing.T) {
	host := newTestHost(t, ReferenceProvider{})
	conn, r := host.dial(t)

	// One over the cap, terminated so the peer can see where the line ends.
	payload := make([]byte, MaxLineBytes+2)
	for i := range payload {
		payload[i] = 'x'
	}
	payload[len(payload)-1] = '\n'
	if _, err := conn.Write(payload); err != nil {
		// The peer may close while we are still writing, which is itself a refusal.
		return
	}

	line, err := readBoundedLine(r, MaxLineBytes)
	if err != nil {
		// A closed connection is an acceptable refusal: the framing is already lost.
		return
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("the refusal must be a protocol error, got %q", line)
	}
	expectErrorCode(t, "oversized request line", resp, CodeProtocolViolation)

	if _, err := readBoundedLine(r, MaxLineBytes); err == nil {
		t.Fatal("the host must close a connection whose framing it can no longer trust")
	}
}

func TestServeHandlesConcurrentConnections(t *testing.T) {
	host := newTestHost(t, ReferenceProvider{})

	const workers, perWorker = 8, 5
	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client, err := NewClient(host.Path, WithTimeout(15*time.Second))
			if err != nil {
				errs <- err
				return
			}
			for i := 0; i < perWorker; i++ {
				if _, err := client.Search(context.Background(), provider.Query{Title: "matrix"}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent client: %v", err)
	}
}

func TestReferenceProviderBehaviour(t *testing.T) {
	ctx := context.Background()
	ref := ReferenceProvider{}

	if err := ref.Describe().Validate(); err != nil {
		t.Fatalf("the reference manifest must be valid: %v", err)
	}

	all, err := ref.Search(ctx, provider.Query{Title: "matrix"})
	if err != nil || len(all) != 2 {
		t.Fatalf(`search "matrix" must find both films, got %d / %v`, len(all), err)
	}
	exact, err := ref.Search(ctx, provider.Query{Title: "The Matrix"})
	if err != nil || len(exact) == 0 || exact[0].Score != 1 {
		t.Fatalf("an exact title must score 1, got %+v / %v", exact, err)
	}
	if _, err := ref.Search(ctx, provider.Query{Title: "matrix", Year: 2003}); err != nil {
		t.Fatalf("search by title and year: %v", err)
	}
	if got, err := ref.Search(ctx, provider.Query{Title: "matrix", Year: 2003}); err != nil || len(got) != 1 || got[0].Year != 2003 {
		t.Fatalf("a stated year must filter, got %+v / %v", got, err)
	}
	if got, err := ref.Search(ctx, provider.Query{TMDBID: 603}); err != nil || len(got) != 1 || got[0].Title != "The Matrix" {
		t.Fatalf("search by id must be exact, got %+v / %v", got, err)
	}
	if got, err := ref.Search(ctx, provider.Query{Title: "no such film"}); err != nil || len(got) != 0 {
		t.Fatalf("an unknown title must be an empty result, got %+v / %v", got, err)
	}
	if _, err := ref.Search(ctx, provider.Query{}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("a search with no criteria must be refused, got %v", err)
	}

	if _, err := ref.Details(ctx, provider.Ref{IMDbID: "tt0133093"}); err != nil {
		t.Fatalf("details by imdb id: %v", err)
	}
	if _, err := ref.Details(ctx, provider.Ref{Title: "the matrix", Year: 1999}); err != nil {
		t.Fatalf("details by exact title and year: %v", err)
	}
	if _, err := ref.Details(ctx, provider.Ref{TMDBID: 999999}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown ref must be ErrNotFound, got %v", err)
	}

	// A known film with no offers and one with no artwork are empty answers, not failures.
	offers, err := ref.Availability(ctx, provider.Ref{TMDBID: 129})
	if err != nil {
		t.Fatalf("availability of a film with no offers: %v", err)
	}
	if len(offers) != 0 {
		t.Fatalf("expected no offers, got %+v", offers)
	}
	art, err := ref.Artwork(ctx, provider.Ref{TMDBID: 129})
	if err != nil {
		t.Fatalf("artwork of a film with no images: %v", err)
	}
	if len(art) != 0 {
		t.Fatalf("expected no artwork, got %+v", art)
	}
	if art, err := ref.Artwork(ctx, provider.Ref{TMDBID: 603}); err != nil || len(art) != 2 {
		t.Fatalf("expected two images for the matrix, got %d / %v", len(art), err)
	}

	if h := ref.Health(ctx); !h.Usable() {
		t.Fatalf("the reference provider must be usable, got %+v", h)
	}
}
