package plugin

// This file is the reference host for the provider protocol: it is what the
// conformance suite runs against and what a plugin author can read to see the
// expected framing.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-catalog/pkg/provider"
)

// ErrNotFound is the error an implementation returns to say "I definitively do not know this
// movie".
//
// It exists so a plugin author can distinguish "no match" (an answer, sent as code
// not_found, which callers treat as a healthy empty result) from "I failed" (sent as code
// internal, which callers retry). Reporting a failure as a no-match would silently poison
// the catalogue; reporting a no-match as a failure would make the fallback chain retry a
// provider that already answered.
var ErrNotFound = errors.New("plugin: not found")

// Impl is what a plugin author implements.
//
// Every method is required even when the manifest does not declare the matching capability:
// Serve refuses to dispatch an undeclared capability without calling the implementation, so
// an author who declares only search still gets a compiling example and an honest
// "unsupported" answer for the rest. Returning an error wrapped in ErrNotFound produces code
// not_found; provider.ErrUnsupported produces code unsupported; anything else produces code
// internal with the message passed through, because a plugin author debugging their own
// process needs the real text.
type Impl interface {
	// Describe returns the manifest. It must be stable for the lifetime of the process: the
	// host publishes it once, so a version that changes mid-run would contradict the
	// identity the caller registered.
	Describe() Manifest
	// Health reports the provider's own condition. It is called on demand and must not
	// block: the caller is waiting with a timeout.
	Health(ctx context.Context) provider.Health
	// Search answers MethodSearch.
	Search(ctx context.Context, q provider.Query) ([]provider.Candidate, error)
	// Details answers MethodDetails. A nil record with a nil error is reported to the caller
	// as not_found, since a provider that knows nothing has nothing to describe.
	Details(ctx context.Context, ref provider.Ref) (*provider.Record, error)
	// Availability answers MethodAvailability.
	Availability(ctx context.Context, ref provider.Ref) ([]provider.Availability, error)
	// Artwork answers MethodArtwork.
	Artwork(ctx context.Context, ref provider.Ref) ([]provider.Artwork, error)
}

// Serve hosts impl on ln until ctx is cancelled, then closes ln and every open connection.
//
// It is the reference implementation of the protocol: correct framing, id echo, rejection of
// unknown methods and malformed params with a protocol error code, and isolation of a
// panicking implementation into an internal-error response instead of a dead host. Because
// it is the reference, it is also what a new plugin author is expected to read (and what
// pkg/plugin/testdata/plugin builds on).
//
// Serve is the owner of ln's lifetime only for closing it: it does not create the socket, so
// the caller decides the path and its permissions. Shutdown is clean — Serve waits for
// in-flight handlers before returning, so a test that cancels and joins cannot leak a
// goroutine into the next test.
//
// It returns nil when the stop was orderly (ctx cancelled, or the owner closed ln) and the
// accept error otherwise. A nil ctx or listener, a nil impl, or an invalid manifest is
// refused before any connection is accepted, because a host that cannot describe itself
// must not pretend to.
func Serve(ctx context.Context, ln net.Listener, impl Impl) error {
	if ctx == nil {
		return errors.New("plugin: Serve requires a context")
	}
	if ln == nil {
		return errors.New("plugin: Serve requires a listener")
	}
	if impl == nil {
		_ = ln.Close()
		return errors.New("plugin: Serve requires an implementation")
	}

	manifest := impl.Describe().withDefaults()
	if err := manifest.Validate(); err != nil {
		_ = ln.Close()
		return fmt.Errorf("plugin: refusing to serve an invalid manifest: %w", err)
	}

	h := &host{impl: impl, manifest: manifest}

	var (
		wg sync.WaitGroup
		mu sync.Mutex
		// conns tracks open connections so shutdown can close them: a handler blocked in a
		// read would otherwise keep Serve waiting for a peer that will never speak again.
		conns = make(map[net.Conn]struct{})
	)
	closeAll := func() {
		mu.Lock()
		defer mu.Unlock()
		for conn := range conns {
			_ = conn.Close()
		}
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
			closeAll()
		case <-done:
		}
	}()

	var acceptErr error
acceptLoop:
	for {
		conn, err := ln.Accept()
		if err != nil {
			switch {
			case ctx.Err() != nil:
				// Cancellation is the documented stop signal; it is not a failure.
			case errors.Is(err, net.ErrClosed):
				// The owner closed the listener to stop Serve.
			default:
				acceptErr = fmt.Errorf("plugin: accept on %s: %w", ln.Addr(), err)
			}
			break acceptLoop
		}

		mu.Lock()
		conns[conn] = struct{}{}
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				mu.Lock()
				delete(conns, conn)
				mu.Unlock()
			}()
			h.serveConn(ctx, conn)
		}()
	}

	_ = ln.Close()
	closeAll()
	wg.Wait()
	return acceptErr
}

// host is one running Serve loop: an implementation plus the manifest it published.
type host struct {
	impl     Impl
	manifest Manifest
}

// serveConn answers requests on one connection until the peer closes it, breaks the framing,
// or the host shuts down.
//
// One connection carries requests strictly in order, so a violation always closes it: after
// a truncated or oversized line there is no way to know where the next request begins, and
// guessing would risk answering one request with another's data.
func (h *host) serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	for {
		if ctx.Err() != nil {
			return
		}
		line, err := readBoundedLine(r, MaxLineBytes)
		if err != nil {
			var violation *ViolationError
			if errors.As(err, &violation) {
				// The request id is unknown here, so the response carries id 0: a peer that
				// broke the frame cannot expect its own id back, and must not read the zero
				// as success.
				h.write(w, errorResponse(0, CodeProtocolViolation, violation.Reason))
			}
			return
		}
		if len(bytes.TrimSpace(line)) == 0 {
			if !h.write(w, errorResponse(0, CodeInvalidRequest, "empty request line")) {
				return
			}
			continue
		}
		if !h.write(w, h.handle(ctx, line)) {
			return
		}
	}
}

// write sends one response, reporting whether the connection is still usable.
//
// A response that cannot be encoded — in practice only one over the line cap — is replaced
// by an internal-error response, so a peer always learns that its answer was refused instead
// of watching the connection disappear.
func (h *host) write(w *bufio.Writer, resp *Response) bool {
	if resp == nil {
		return false
	}
	line, err := encodeLine(resp)
	if err != nil {
		line, err = encodeLine(errorResponse(resp.ID, CodeInternal, "response cannot be encoded: "+err.Error()))
		if err != nil {
			return false
		}
	}
	if _, err := w.Write(line); err != nil {
		return false
	}
	return w.Flush() == nil
}

// handle parses one request line and answers it.
//
// Malformed JSON is answered with code invalid_request and id 0: the id cannot be trusted
// from a line that did not parse, and echoing a guess would defeat the id-matching rule the
// client relies on.
func (h *host) handle(ctx context.Context, line []byte) *Response {
	var req Request
	if err := decodeLine(line, &req); err != nil {
		return errorResponse(0, CodeInvalidRequest, err.Error())
	}
	return h.dispatch(ctx, req)
}

// dispatch routes one parsed request. A panicking implementation is converted into an
// internal-error response so one bad call cannot take the host — and therefore every other
// in-flight request — down with it.
func (h *host) dispatch(ctx context.Context, req Request) (resp *Response) {
	defer func() {
		if r := recover(); r != nil {
			resp = errorResponse(req.ID, CodeInternal, fmt.Sprintf("provider panicked: %v", r))
		}
	}()

	if req.Protocol != ProtocolVersion {
		return errorResponse(req.ID, CodeInvalidRequest,
			fmt.Sprintf("unsupported protocol %q, expected %q", req.Protocol, ProtocolVersion))
	}

	switch req.Method {
	case MethodDescribe:
		return resultResponse(req.ID, h.manifest)

	case MethodHealth:
		return resultResponse(req.ID, healthToDTO(h.impl.Health(ctx)))

	case MethodSearch:
		var params SearchParams
		if bad := h.decodeFor(req, provider.CapSearch, &params); bad != nil {
			return bad
		}
		if !params.Query.hasIdentifier() {
			return errorResponse(req.ID, CodeInvalidRequest, "params.query needs a title, tmdb_id or imdb_id")
		}
		candidates, err := h.impl.Search(ctx, queryFromDTO(params.Query))
		if err != nil {
			return implError(req.ID, err)
		}
		out := make([]CandidateDTO, len(candidates))
		for i, c := range candidates {
			out[i] = candidateToDTO(c)
		}
		return resultResponse(req.ID, SearchResult{Candidates: out})

	case MethodDetails:
		var params RefParams
		if bad := h.decodeFor(req, provider.CapDetails, &params); bad != nil {
			return bad
		}
		if !params.Ref.hasIdentifier() {
			return errorResponse(req.ID, CodeInvalidRequest, "params.ref needs at least one identifier or a title")
		}
		record, err := h.impl.Details(ctx, refFromDTO(params.Ref))
		if err != nil {
			return implError(req.ID, err)
		}
		if record == nil {
			// A provider that returns no record and no error knows nothing; saying so is
			// honest, and inventing a blank record would be fabricated data.
			return errorResponse(req.ID, CodeNotFound, "provider returned no record for the given ref")
		}
		return resultResponse(req.ID, DetailsResult{Record: recordToDTO(*record)})

	case MethodAvailability:
		var params RefParams
		if bad := h.decodeFor(req, provider.CapAvailability, &params); bad != nil {
			return bad
		}
		if !params.Ref.hasIdentifier() {
			return errorResponse(req.ID, CodeInvalidRequest, "params.ref needs at least one identifier or a title")
		}
		offers, err := h.impl.Availability(ctx, refFromDTO(params.Ref))
		if err != nil {
			return implError(req.ID, err)
		}
		return resultResponse(req.ID, AvailabilityResult{Offers: availabilityToDTO(offers)})

	case MethodArtwork:
		var params RefParams
		if bad := h.decodeFor(req, provider.CapArtwork, &params); bad != nil {
			return bad
		}
		if !params.Ref.hasIdentifier() {
			return errorResponse(req.ID, CodeInvalidRequest, "params.ref needs at least one identifier or a title")
		}
		art, err := h.impl.Artwork(ctx, refFromDTO(params.Ref))
		if err != nil {
			return implError(req.ID, err)
		}
		return resultResponse(req.ID, ArtworkResult{Artwork: artworkToDTO(art)})

	default:
		return errorResponse(req.ID, CodeUnknownMethod, fmt.Sprintf("unknown method %q", req.Method))
	}
}

// decodeFor checks that the published manifest declares cap and decodes the params body,
// returning a ready-made error response when either step fails.
//
// The capability is checked before the params on purpose: a caller that asks for work the
// provider never promised should be told exactly that, not given a complaint about the shape
// of its arguments.
func (h *host) decodeFor(req Request, cap provider.Capability, params any) *Response {
	if !h.manifest.Declares(cap) {
		return errorResponse(req.ID, CodeUnsupported,
			fmt.Sprintf("provider %q does not declare capability %q", h.manifest.ID, cap))
	}
	if len(req.Params) == 0 {
		// Absent params is an empty object, not a decode error: the field is optional in the
		// envelope, and the per-method validation below reports anything genuinely missing.
		req.Params = json.RawMessage("{}")
	}
	if err := json.Unmarshal(req.Params, params); err != nil {
		return errorResponse(req.ID, CodeInvalidRequest, fmt.Sprintf("params: %v", err))
	}
	return nil
}

// implError translates an implementation's error into a protocol error code.
func implError(id uint64, err error) *Response {
	switch {
	case errors.Is(err, ErrNotFound):
		return errorResponse(id, CodeNotFound, err.Error())
	case errors.Is(err, provider.ErrUnsupported):
		return errorResponse(id, CodeUnsupported, err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return errorResponse(id, CodeInternal, err.Error())
	}
	return errorResponse(id, CodeInternal, err.Error())
}

// resultResponse marshals a result body.
func resultResponse(id uint64, result any) *Response {
	raw, err := json.Marshal(result)
	if err != nil {
		return errorResponse(id, CodeInternal, fmt.Sprintf("encode result: %v", err))
	}
	return &Response{ID: id, Result: raw}
}

// errorResponse builds an error response.
func errorResponse(id uint64, code, message string) *Response {
	return &Response{ID: id, Error: &ErrorBody{Code: code, Message: message}}
}

// healthToDTO projects provider.Health onto the wire form.
func healthToDTO(h provider.Health) HealthResult {
	out := HealthResult{State: string(h.State), Reason: h.Reason}
	if !h.RetryAfter.IsZero() {
		out.RetryAfter = h.RetryAfter.UTC().Format(time.RFC3339)
	}
	return out
}

// ReferenceProvider is a complete, in-memory example plugin: the executable specification a
// new provider author copies.
//
// It serves a fixed three-title catalogue and is deliberately small, so the interesting part
// — framing, id echo, error codes, capability gating — is the only thing left to read. It is
// a fixture, not an enrichment source: it must never be registered in production, and its
// image URLs use the reserved .invalid TLD so nobody can mistake them for real artwork.
type ReferenceProvider struct{}

// referenceFilm is one row of the example catalogue.
type referenceFilm struct {
	title    string
	year     int
	tmdbID   int
	imdbID   string
	overview string
	rating   float64
	runtime  int
	genres   []string
	offers   []provider.Availability
}

// referenceCatalogue is the fixed data the example serves.
var referenceCatalogue = []referenceFilm{
	{
		title:    "The Matrix",
		year:     1999,
		tmdbID:   603,
		imdbID:   "tt0133093",
		overview: "A hacker learns the world he lives in is a simulation.",
		rating:   8.2,
		runtime:  136,
		genres:   []string{"Action", "Science Fiction"},
		offers: []provider.Availability{
			{ProviderName: "ExampleStream", Region: "US", OfferType: "flatrate", URL: "https://example.invalid/watch/the-matrix"},
			{ProviderName: "ExampleStore", Region: "US", OfferType: "buy", Price: 14.99, Currency: "USD", URL: "https://example.invalid/buy/the-matrix"},
		},
	},
	{
		title:    "The Matrix Reloaded",
		year:     2003,
		tmdbID:   604,
		imdbID:   "tt0234215",
		overview: "The resistance fights to protect Zion.",
		rating:   7.2,
		runtime:  138,
		genres:   []string{"Action", "Science Fiction"},
		offers: []provider.Availability{
			{ProviderName: "ExampleStream", Region: "US", OfferType: "flatrate", URL: "https://example.invalid/watch/the-matrix-reloaded"},
		},
	},
	{
		title:    "Spirited Away",
		year:     2001,
		tmdbID:   129,
		imdbID:   "tt0245429",
		overview: "A girl wanders into a world of spirits.",
		rating:   8.5,
		runtime:  125,
		genres:   []string{"Animation", "Fantasy"},
		offers:   []provider.Availability{},
	},
}

// Describe returns the example manifest: metadata kind, all four carried capabilities.
func (ReferenceProvider) Describe() Manifest {
	return Manifest{
		ID:           "reference",
		Name:         "Reference Plugin",
		Version:      "1.0.0",
		Kind:         string(provider.KindMetadata),
		Capabilities: []string{string(provider.CapSearch), string(provider.CapDetails), string(provider.CapAvailability), string(provider.CapArtwork)},
		Protocol:     ProtocolVersion,
	}
}

// Health reports the example as healthy: it answers every request immediately.
func (ReferenceProvider) Health(context.Context) provider.Health {
	return provider.Health{State: provider.HealthHealthy, Reason: "in-memory reference plugin"}
}

// Search matches the example catalogue by id or by case-insensitive title substring, and
// returns nothing at all for a query it has never heard of — the honest no-match.
func (ReferenceProvider) Search(_ context.Context, q provider.Query) ([]provider.Candidate, error) {
	if !queryToDTO(q).hasIdentifier() {
		return nil, fmt.Errorf("%w: search needs a title or an id", provider.ErrUnsupported)
	}
	wanted := strings.ToLower(strings.TrimSpace(q.Title))
	out := make([]provider.Candidate, 0, len(referenceCatalogue))
	for _, f := range referenceCatalogue {
		score, ok := referenceScore(f, q, wanted)
		if !ok {
			continue
		}
		out = append(out, provider.Candidate{
			ProviderID:   "reference",
			ProviderName: "Reference Plugin",
			Title:        f.title,
			Year:         f.year,
			TMDBID:       f.tmdbID,
			IMDbID:       f.imdbID,
			Overview:     f.overview,
			PosterURL:    "https://example.invalid/poster/" + strconv.Itoa(f.tmdbID) + ".jpg",
			Score:        score,
		})
	}
	return out, nil
}

// referenceScore decides whether one film matches a query and how strongly. Ids win outright;
// otherwise the title decides, and a stated year that contradicts the film excludes it.
func referenceScore(f referenceFilm, q provider.Query, loweredTitle string) (float64, bool) {
	switch {
	case q.TMDBID != 0:
		return 1, q.TMDBID == f.tmdbID
	case q.IMDbID != "":
		return 1, q.IMDbID == f.imdbID
	case loweredTitle == "":
		return 0, false
	}
	if q.Year != 0 && q.Year != f.year {
		return 0, false
	}
	title := strings.ToLower(f.title)
	switch {
	case title == loweredTitle:
		return 1, true
	case strings.HasPrefix(title, loweredTitle):
		return 0.75, true
	case strings.Contains(title, loweredTitle):
		return 0.5, true
	}
	return 0, false
}

// Details resolves a ref that explicitly names an id, and answers ErrNotFound otherwise.
//
// The title is only honoured together with a year or a full title match, because a lookup
// that silently picks one of two films called "The Matrix" would fabricate a resolution.
func (ReferenceProvider) Details(_ context.Context, ref provider.Ref) (*provider.Record, error) {
	f, ok := referenceLookup(refToDTO(ref))
	if !ok {
		return nil, fmt.Errorf("%w: reference plugin has no record for %s", ErrNotFound, describeRef(ref))
	}
	return &provider.Record{
		Title:       f.title,
		Year:        f.year,
		Overview:    f.overview,
		Runtime:     f.runtime,
		Genres:      f.genres,
		TMDBID:      f.tmdbID,
		IMDbID:      f.imdbID,
		PosterURL:   "https://example.invalid/poster/" + strconv.Itoa(f.tmdbID) + ".jpg",
		BackdropURL: "https://example.invalid/backdrop/" + strconv.Itoa(f.tmdbID) + ".jpg",
		Rating:      f.rating,
	}, nil
}

// Availability lists the example offers for a known film. A known film with no offers
// returns an empty list, which is a different answer from "unknown film".
func (ReferenceProvider) Availability(_ context.Context, ref provider.Ref) ([]provider.Availability, error) {
	f, ok := referenceLookup(refToDTO(ref))
	if !ok {
		return nil, fmt.Errorf("%w: reference plugin has no offers for %s", ErrNotFound, describeRef(ref))
	}
	out := make([]provider.Availability, len(f.offers))
	copy(out, f.offers)
	return out, nil
}

// Artwork lists one poster and one backdrop for a known film. SPIRITED AWAY deliberately has
// no artwork entry, so the empty-list path is exercised by the conformance suite.
func (ReferenceProvider) Artwork(_ context.Context, ref provider.Ref) ([]provider.Artwork, error) {
	f, ok := referenceLookup(refToDTO(ref))
	if !ok {
		return nil, fmt.Errorf("%w: reference plugin has no artwork for %s", ErrNotFound, describeRef(ref))
	}
	if f.tmdbID == 129 {
		return []provider.Artwork{}, nil
	}
	id := strconv.Itoa(f.tmdbID)
	return []provider.Artwork{
		{Type: "poster", URL: "https://example.invalid/poster/" + id + ".jpg", Width: 500, Height: 750, Language: "en"},
		{Type: "backdrop", URL: "https://example.invalid/backdrop/" + id + ".jpg", Width: 1920, Height: 1080, Language: "en"},
	}, nil
}

// referenceLookup resolves a ref against the example catalogue by id, or by an exact
// title (plus year when one is given). It never guesses between two titles.
func referenceLookup(ref RefDTO) (referenceFilm, bool) {
	switch {
	case ref.TMDBID != 0:
		for _, f := range referenceCatalogue {
			if f.tmdbID == ref.TMDBID {
				return f, true
			}
		}
		return referenceFilm{}, false
	case ref.IMDbID != "":
		for _, f := range referenceCatalogue {
			if f.imdbID == ref.IMDbID {
				return f, true
			}
		}
		return referenceFilm{}, false
	case ref.Title != "":
		wanted := strings.ToLower(strings.TrimSpace(ref.Title))
		var found []referenceFilm
		for _, f := range referenceCatalogue {
			if strings.ToLower(f.title) != wanted {
				continue
			}
			if ref.Year != 0 && ref.Year != f.year {
				continue
			}
			found = append(found, f)
		}
		if len(found) == 1 {
			return found[0], true
		}
	}
	return referenceFilm{}, false
}

// describeRef renders a ref for an error message without leaking a Go struct dump.
func describeRef(ref provider.Ref) string {
	switch {
	case ref.TMDBID != 0:
		return "tmdb_id=" + strconv.Itoa(ref.TMDBID)
	case ref.IMDbID != "":
		return "imdb_id=" + ref.IMDbID
	case ref.Title != "":
		return fmt.Sprintf("title=%q year=%d", ref.Title, ref.Year)
	}
	return "an empty ref"
}

// ReferenceFixtures returns the conformance fixtures that match ReferenceProvider: a query it
// can answer, a ref it can resolve, and inputs it must refuse. A plugin author runs the suite
// with their own fixtures; this exists so the example and the suite cannot drift apart.
func ReferenceFixtures() Fixtures {
	return Fixtures{
		SearchQuery:  provider.Query{Title: "matrix"},
		KnownRef:     provider.Ref{TMDBID: 603},
		MissingRef:   provider.Ref{TMDBID: 999999},
		MissingQuery: provider.Query{Title: "no such film in this catalogue"},
	}
}
