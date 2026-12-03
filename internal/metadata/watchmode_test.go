package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-catalog/internal/config"
)

// ============================================================================
// Watchmode Client Tests
//
// The client is exercised over real sockets via httptest.NewServer. Key
// rotation is driven by handing the client several keys directly: production
// config only carries one Watchmode key today, so multi-key rotation is only
// reachable white-box. The rotation loop itself is production code and is what
// these tests prove.
//
// The contract these tests pin is the live one, established against
// api.watchmode.com:
//
//	GET /v1/search/?search_field=tmdb_movie_id&search_value={id}&types=movie
//	    → {"title_results":[{"id":<watchmode id>,...}],"people_results":[]}
//	GET /v1/title/{watchmode_id}/details/?append_to_response=sources
//	    → {"plot_overview":..., "poster":..., "runtime_minutes":...}
//
// The previous shape (base URL without /v1, path /title/search, parameter
// tmdb_id) 404s on every call, which is exactly what the live scan recorded.
// ============================================================================

// watchmodeSearchJSON is a realistic GET /v1/search/ response. Watchmode ids are
// their own namespace: TMDB 603 maps to Watchmode 1406847.
const watchmodeSearchJSON = `{
	"title_results": [
		{"resultType": "title", "id": 1406847, "name": "The Matrix", "type": "movie", "year": 1999, "imdb_id": "tt0133093", "tmdb_id": 603, "tmdb_type": "movie"}
	],
	"people_results": []
}`

const watchmodeEmptySearchJSON = `{"title_results": [], "people_results": []}`

// watchmodeDetailsJSON is a trimmed real GET /v1/title/{id}/details/ payload.
const watchmodeDetailsJSON = `{
	"id": 1406847,
	"title": "The Matrix",
	"original_title": "The Matrix",
	"plot_overview": "A computer hacker begins to suspect that reality is not what it seems.",
	"type": "movie",
	"runtime_minutes": 136,
	"year": 1999,
	"release_date": "1999-03-31",
	"imdb_id": "tt0133093",
	"tmdb_id": 603,
	"tmdb_type": "movie",
	"genres": [1, 15],
	"genre_names": ["Action", "Science Fiction"],
	"user_rating": 8.5,
	"critic_score": 78,
	"us_rating": "R",
	"poster": "https://image.tmdb.org/t/p/w342/dXNAPwY7VrqMAo51EKhhCJfaGb5.jpg",
	"backdrop": "https://image.tmdb.org/t/p/w780/tlm8UkiQsitc8rSuIAscQDCnP8d.jpg",
	"original_language": "en",
	"trailer": "https://www.youtube.com/watch?v=wN1i24rbwe8",
	"sources": [
		{"source_name": "netflix", "source_id": 203, "name": "Netflix", "type": "sub", "region": "us", "web_url": "https://watchmode.com/42", "format": "HD", "price": "9.99"}
	]
}`

// watchmodeKeyRecorder collects the apiKey query parameter and request URI seen
// per request.
type watchmodeKeyRecorder struct {
	mu   sync.Mutex
	keys []string
	uris []string
}

func (r *watchmodeKeyRecorder) record(req *http.Request) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, req.URL.Query().Get("apiKey"))
	r.uris = append(r.uris, req.URL.RequestURI())
	return len(r.keys)
}

func (r *watchmodeKeyRecorder) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.keys))
	copy(out, r.keys)
	return out
}

func (r *watchmodeKeyRecorder) seenURIs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.uris))
	copy(out, r.uris)
	return out
}

func newWatchmodeTestClient(baseURL string, keys ...string) *WatchmodeClient {
	cfg := config.Watchmode{
		APIKey:             keys[0],
		BaseURL:            baseURL,
		TimeoutSeconds:     5,
		RateLimitPerSecond: 1000,
	}
	client := NewWatchmodeClient(cfg)
	client.apiKeys = append([]string(nil), keys...)
	client.keyIndex = 0
	return client
}

// watchmodeOKHandler serves the two-call flow: search first, details second.
func watchmodeOKHandler(t *testing.T, rec *watchmodeKeyRecorder) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if rec != nil {
			rec.record(r)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/search"):
			if _, err := w.Write([]byte(watchmodeSearchJSON)); err != nil {
				t.Errorf("write search response: %v", err)
			}
		case strings.HasPrefix(r.URL.Path, "/v1/title/"):
			if _, err := w.Write([]byte(watchmodeDetailsJSON)); err != nil {
				t.Errorf("write details response: %v", err)
			}
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestNewWatchmodeClient(t *testing.T) {
	cfg := config.Watchmode{
		APIKey:             "wm-key",
		BaseURL:            "https://api.watchmode.com/v1/",
		TimeoutSeconds:     9,
		RateLimitPerSecond: 2,
	}

	client := NewWatchmodeClient(cfg)
	if client == nil {
		t.Fatal("NewWatchmodeClient returned nil")
	}
	// Either config style must collapse to the bare host, because every request
	// path adds /v1 itself.
	if client.baseURL != "https://api.watchmode.com" {
		t.Errorf("baseURL = %q, want the /v1 and trailing slash trimmed", client.baseURL)
	}
	if len(client.apiKeys) != 1 || client.apiKeys[0] != "wm-key" {
		t.Errorf("apiKeys = %v, want [wm-key]", client.apiKeys)
	}
	if client.client == nil || client.rateLimiter == nil {
		t.Error("expected http client and rate limiter to be initialised")
	}
}

func TestNormalizeWatchmodeBaseURL(t *testing.T) {
	tests := map[string]string{
		"https://api.watchmode.com":     "https://api.watchmode.com",
		"https://api.watchmode.com/":    "https://api.watchmode.com",
		"https://api.watchmode.com/v1":  "https://api.watchmode.com",
		"https://api.watchmode.com/v1/": "https://api.watchmode.com",
		" http://127.0.0.1:1234 ":       "http://127.0.0.1:1234",
		"":                              "",
	}
	for in, want := range tests {
		if got := normalizeWatchmodeBaseURL(in); got != want {
			t.Errorf("normalizeWatchmodeBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewWatchmodeClient_EmptyKeyStillUsable(t *testing.T) {
	client := NewWatchmodeClient(config.Watchmode{BaseURL: "https://x", TimeoutSeconds: 1, RateLimitPerSecond: 1})
	if len(client.apiKeys) != 1 {
		t.Fatalf("apiKeys = %v, want exactly one (possibly empty) key so rotation cannot divide by zero", client.apiKeys)
	}
}

func TestWatchmodeClient_NextAPIKey_RoundRobin(t *testing.T) {
	client := newWatchmodeTestClient("https://x", "k1", "k2", "k3")

	var got []string
	for i := 0; i < 7; i++ {
		got = append(got, client.nextAPIKey())
	}
	want := []string{"k1", "k2", "k3", "k1", "k2", "k3", "k1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("rotation = %v, want %v", got, want)
	}
}

func TestWatchmodeClient_NextAPIKey_ConcurrentRotationIsFair(t *testing.T) {
	client := newWatchmodeTestClient("https://x", "k1", "k2", "k3")

	const calls = 300
	counts := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := client.nextAPIKey()
			mu.Lock()
			counts[key]++
			mu.Unlock()
		}()
	}
	wg.Wait()

	if len(counts) != 3 {
		t.Fatalf("expected all 3 keys to be used, got %v", counts)
	}
	for key, n := range counts {
		if n != calls/3 {
			t.Errorf("key %s used %d times, want exactly %d", key, n, calls/3)
		}
	}
}

// TestWatchmodeClient_SearchByTMDBID_Success asserts the whole two-call
// contract: search path, parameters, details path, and field mapping.
func TestWatchmodeClient_SearchByTMDBID_Success(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(watchmodeOKHandler(t, rec))
	defer server.Close()

	resp, err := newWatchmodeTestClient(server.URL, "wm-key").SearchByTMDBID(context.Background(), 603)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	uris := rec.seenURIs()
	if len(uris) != 2 {
		t.Fatalf("requests = %v, want 2 (search then details)", uris)
	}

	searchURI := uris[0]
	for _, want := range []string{
		"/v1/search/",
		"search_field=tmdb_movie_id",
		"search_value=603",
		"types=movie",
		"apiKey=wm-key",
	} {
		if !strings.Contains(searchURI, want) {
			t.Errorf("search request %q is missing %q", searchURI, want)
		}
	}
	if strings.Contains(searchURI, "tmdb_id=") {
		t.Errorf("search request %q still uses the non-existent tmdb_id parameter", searchURI)
	}

	detailsURI := uris[1]
	if !strings.HasPrefix(detailsURI, "/v1/title/1406847/details/?") {
		t.Errorf("details request = %q, want /v1/title/1406847/details/?... (Watchmode id, not TMDB id)", detailsURI)
	}
	if !strings.Contains(detailsURI, "append_to_response=sources") {
		t.Errorf("details request %q is missing append_to_response=sources", detailsURI)
	}
	if strings.Contains(detailsURI, "regions=") {
		t.Errorf("details request %q must not pin a region (an unentitled region fails the whole call)", detailsURI)
	}

	if keys := rec.seen(); len(keys) != 2 || keys[0] != "wm-key" || keys[1] != "wm-key" {
		t.Errorf("keys = %v, want the same key on both calls", keys)
	}

	if resp == nil {
		t.Fatal("expected response, got nil")
	}
	if resp.ID != 1406847 || resp.Title != "The Matrix" || resp.Year != 1999 {
		t.Errorf("identity fields wrong: %+v", resp)
	}
	if resp.IMDbID != "tt0133093" || resp.TMDbID != 603 {
		t.Errorf("id fields wrong: %+v", resp)
	}
	if resp.Type != "movie" || resp.Runtime != 136 {
		t.Errorf("classification fields wrong: %+v", resp)
	}
	if resp.Overview == "" {
		t.Error("plot_overview did not decode into Overview")
	}
	if resp.PosterURL == "" || resp.BackdropURL == "" {
		t.Errorf("artwork fields wrong: %+v", resp)
	}
	if resp.Rating != "8.5" {
		t.Errorf("Rating = %q, want 8.5 formatted from user_rating", resp.Rating)
	}
	if len(resp.Genres) != 2 || resp.Genres[0] != "Action" {
		t.Errorf("genres = %v, want genre_names", resp.Genres)
	}
	if resp.ReleaseDate != "1999-03-31" || resp.Language != "en" {
		t.Errorf("release/language wrong: %+v", resp)
	}
	if resp.Trailer == "" {
		t.Error("trailer URL did not decode")
	}
	if len(resp.Sources) != 1 || resp.Sources[0].SourceName != "netflix" || resp.Sources[0].Name != "Netflix" {
		t.Errorf("sources = %+v, want the offer with its display name", resp.Sources)
	}
}

// TestWatchmodeClient_SearchByTMDBID_NoResults pins the documented empty
// search: 200 with no title_results means "not in Watchmode", not an error, and
// must not trigger the details call.
func TestWatchmodeClient_SearchByTMDBID_NoResults(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if _, err := w.Write([]byte(watchmodeEmptySearchJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	resp, err := newWatchmodeTestClient(server.URL, "wm-key").SearchByTMDBID(context.Background(), 99999999)
	if err != nil {
		t.Fatalf("empty search must not be an error, got %v", err)
	}
	if resp != nil {
		t.Fatalf("expected nil response for no matches, got %+v", resp)
	}
	if uris := rec.seenURIs(); len(uris) != 1 {
		t.Errorf("requests = %v, want exactly 1 (no details call without a match)", uris)
	}
}

func TestWatchmodeClient_SearchByTMDBID_RotatesKeyOn401(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.URL.Query().Get("apiKey") == "dead-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		watchmodeOKHandler(t, nil)(w, r)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "dead-key", "live-key")
	resp, err := client.SearchByTMDBID(context.Background(), 603)
	if err != nil {
		t.Fatalf("expected rotation to succeed, got %v", err)
	}
	if resp == nil || resp.Title != "The Matrix" {
		t.Fatalf("expected parsed response after rotation, got %+v", resp)
	}

	keys := rec.seen()
	// dead-key is rejected on the search call; live-key then makes both calls.
	want := []string{"dead-key", "live-key", "live-key"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Errorf("key sequence = %v, want %v", keys, want)
	}
}

func TestWatchmodeClient_SearchByTMDBID_RotatesKeyOn403(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.URL.Query().Get("apiKey") != "third-key" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		watchmodeOKHandler(t, nil)(w, r)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "k1", "k2", "third-key")
	if _, err := client.SearchByTMDBID(context.Background(), 603); err != nil {
		t.Fatalf("expected third key to succeed, got %v", err)
	}

	keys := rec.seen()
	// Two rejected searches (k1, k2), then third-key makes both calls.
	if len(keys) != 4 {
		t.Fatalf("requests = %v, want 4 (two rejected searches + two calls with third-key)", keys)
	}
	if keys[2] != "third-key" || keys[3] != "third-key" {
		t.Errorf("key sequence = %v, want third-key for the last two calls", keys)
	}
}

func TestWatchmodeClient_SearchByTMDBID_RotatesKeyOn429(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.URL.Query().Get("apiKey") == "throttled-key" {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		watchmodeOKHandler(t, nil)(w, r)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "throttled-key", "fresh-key")
	resp, err := client.SearchByTMDBID(context.Background(), 603)
	if err != nil {
		t.Fatalf("429 must rotate to the next key, got error: %v", err)
	}
	if resp == nil || resp.ID != 1406847 {
		t.Fatalf("expected payload from the fresh key, got %+v", resp)
	}

	if keys := rec.seen(); len(keys) != 3 || keys[1] != "fresh-key" {
		t.Errorf("retry sequence = %v, want [throttled-key fresh-key fresh-key]", keys)
	}
}

func TestWatchmodeClient_SearchByTMDBID_AllKeysExhausted(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "a", "b", "c")
	resp, err := client.SearchByTMDBID(context.Background(), 603)
	if err == nil {
		t.Fatal("expected error once every key is rejected")
	}
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if !strings.Contains(err.Error(), "failed after 3 key attempts") {
		t.Errorf("error = %q, want it to report 3 exhausted key attempts", err.Error())
	}
	if !strings.Contains(err.Error(), "status 401") {
		t.Errorf("error = %q, want it to carry the last status", err.Error())
	}
	if keys := rec.seen(); len(keys) != 3 {
		t.Errorf("requests = %v, want exactly 3 (one per key)", keys)
	}
}

func TestWatchmodeClient_SearchByTMDBID_NoRotationOn500(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "k1", "k2", "k3")
	resp, err := client.SearchByTMDBID(context.Background(), 603)
	if err == nil {
		t.Fatal("expected error on 500")
	}
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if !strings.Contains(err.Error(), "watchmode status 500") {
		t.Errorf("error = %q, want plain status error", err.Error())
	}
	// A server-side fault is not a credential problem: burning every key would
	// trip the provider cooldown logic for no reason.
	if keys := rec.seen(); len(keys) != 1 {
		t.Errorf("requests = %v, want 1 (500 must not rotate keys)", keys)
	}
}

// TestWatchmodeClient_SearchByTMDBID_DetailsNotFound covers a stale Watchmode
// id: the search matches but the details endpoint 404s. That is one clean,
// non-retryable error — never a fake empty success.
func TestWatchmodeClient_SearchByTMDBID_DetailsNotFound(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if strings.HasPrefix(r.URL.Path, "/v1/search") {
			if _, err := w.Write([]byte(watchmodeSearchJSON)); err != nil {
				t.Errorf("write response: %v", err)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	resp, err := newWatchmodeTestClient(server.URL, "wm-key", "spare").SearchByTMDBID(context.Background(), 603)
	if err == nil {
		t.Fatal("expected error when details 404s")
	}
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if !strings.Contains(err.Error(), "watchmode status 404") {
		t.Errorf("error = %q, want watchmode status 404", err.Error())
	}
	if uris := rec.seenURIs(); len(uris) != 2 {
		t.Errorf("requests = %v, want 2 (404 must not rotate keys)", uris)
	}
}

func TestWatchmodeClient_SearchByTMDBID_MalformedJSON(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if _, err := w.Write([]byte(`{"title_results": [`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "k1", "k2")
	resp, err := client.SearchByTMDBID(context.Background(), 603)
	if err == nil {
		t.Fatal("expected decode error")
	}
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if !strings.Contains(err.Error(), "decode watchmode") {
		t.Errorf("error = %q, want decode watchmode", err.Error())
	}
	if keys := rec.seen(); len(keys) != 1 {
		t.Errorf("requests = %v, want 1 (decode failure must not rotate keys)", keys)
	}
}

func TestWatchmodeClient_SearchByTMDBID_MalformedDetailsJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/search") {
			if _, err := w.Write([]byte(watchmodeSearchJSON)); err != nil {
				t.Errorf("write response: %v", err)
			}
			return
		}
		if _, err := w.Write([]byte(`{"sources": [`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	if _, err := newWatchmodeTestClient(server.URL, "k1").SearchByTMDBID(context.Background(), 603); err == nil {
		t.Fatal("expected decode error for the details payload")
	} else if !strings.Contains(err.Error(), "decode watchmode") {
		t.Errorf("error = %q, want decode watchmode", err.Error())
	}
}

func TestWatchmodeClient_SearchByTMDBID_ContextCancelledDoesNotRotate(t *testing.T) {
	release := make(chan struct{})
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	client := newWatchmodeTestClient(server.URL, "k1", "k2")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	resp, err := client.SearchByTMDBID(ctx, 603)
	if err == nil {
		t.Fatal("expected context deadline error")
	}
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if keys := rec.seen(); len(keys) != 1 {
		t.Errorf("requests = %v, want 1 (transport errors must not rotate keys)", keys)
	}
}

func TestWatchmodeClient_SearchByTMDBID_ServerClosed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := server.URL
	server.Close() // transport-level failure, not an HTTP status

	client := newWatchmodeTestClient(url, "k1", "k2")
	resp, err := client.SearchByTMDBID(context.Background(), 603)
	if err == nil {
		t.Fatal("expected transport error against a closed server")
	}
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if !strings.Contains(err.Error(), "watchmode request") {
		t.Errorf("error = %q, want it wrapped as watchmode request", err.Error())
	}
}

func TestWatchmodeResponse_ToMovie(t *testing.T) {
	var resp WatchmodeResponse
	if err := json.Unmarshal([]byte(watchmodeDetailsJSON), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// user_rating is the numeric source of the formatted Rating field.
	resp.Rating = "8.5"

	movie := resp.ToMovie()
	if movie == nil {
		t.Fatal("ToMovie returned nil")
	}
	if movie.CanonicalTitle != "The Matrix" || movie.OriginalTitle != "The Matrix" {
		t.Errorf("titles wrong: %+v", movie)
	}
	if movie.Year != 1999 || movie.Runtime != 136 || movie.Rating != "8.5" {
		t.Errorf("basic fields wrong: %+v", movie)
	}
	if movie.Plot == "" {
		t.Error("plot did not map from plot_overview")
	}
	if movie.PosterPath == "" || movie.BackdropPath == "" {
		t.Errorf("artwork wrong: %+v", movie)
	}
	if movie.TMDBID != 603 || movie.IMDBID != "tt0133093" {
		t.Errorf("ids wrong: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
	if len(movie.Genres) != 2 || movie.ReleaseDate != "1999-03-31" {
		t.Errorf("genres/release wrong: %+v", movie)
	}
	providers, ok := movie.WatchProviders["netflix"]
	if !ok || len(providers) != 1 || providers[0] != "Netflix" {
		t.Errorf("watch providers = %v, want netflix mapped to its display name", movie.WatchProviders)
	}
}

func TestWatchmodeResponse_ToMovie_EmptyIDsLeftAlone(t *testing.T) {
	resp := WatchmodeResponse{Title: "Bare", Year: 1999}
	movie := resp.ToMovie()
	if movie.TMDBID != 0 {
		t.Errorf("TMDBID = %d, want 0 when absent", movie.TMDBID)
	}
	if movie.IMDBID != "" {
		t.Errorf("IMDBID = %q, want empty when absent", movie.IMDBID)
	}
	if movie.Rating != "" {
		t.Errorf("Rating = %q, want empty when no user_rating", movie.Rating)
	}
	if len(movie.WatchProviders) != 0 {
		t.Errorf("watch providers = %v, want empty map for no sources", movie.WatchProviders)
	}
}

func TestWatchmodeResponse_ToMovie_MultipleSourcesSameProvider(t *testing.T) {
	resp := WatchmodeResponse{
		Title: "Multi",
		Sources: []WatchmodeSource{
			{SourceName: "amazon", Name: "Amazon Prime", Type: "sub"},
			{SourceName: "amazon", Name: "Amazon Rent", Type: "rent"},
			{SourceName: "netflix", Name: "Netflix", Type: "sub"},
		},
	}
	movie := resp.ToMovie()
	if len(movie.WatchProviders["amazon"]) != 2 {
		t.Errorf("Amazon offers = %v, want both purchase options grouped", movie.WatchProviders["amazon"])
	}
	if len(movie.WatchProviders["netflix"]) != 1 {
		t.Errorf("Netflix offers = %v, want one", movie.WatchProviders["netflix"])
	}
}

func TestWatchmodeResponse_ToMovie_SourceWithoutName(t *testing.T) {
	resp := WatchmodeResponse{
		Title:   "Fallback",
		Sources: []WatchmodeSource{{SourceName: "netflix"}},
	}
	movie := resp.ToMovie()
	if got := movie.WatchProviders["netflix"]; len(got) != 1 || got[0] != "netflix" {
		t.Errorf("offers = %v, want the source name as fallback", got)
	}
}
