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
// ============================================================================

const watchmodeTitleJSON = `{
	"id": 42,
	"title": "The Gate",
	"original_title": "The Gate",
	"year": 1987,
	"imdb_id": "tt0093075",
	"tmdb_id": 24929,
	"type": "movie",
	"runtime": 85,
	"rating": "6.7",
	"poster_url": "https://cdn.watchmode.com/posters/42.jpg",
	"backdrop_url": "https://cdn.watchmode.com/backdrops/42.jpg",
	"overview": "Kids open a gate to a demon realm.",
	"genres": ["Horror", "Fantasy"],
	"countries": ["US", "CA"],
	"release_date": "1987-05-15",
	"external_ids": {"imdb": "tt0093075", "tmdb": "24929"},
	"sources": [
		{"source_name": "Netflix", "source_id": 203, "type": "sub", "link": "https://n.example/42", "price": "0.00", "quality": "HD", "display_name": "Netflix"}
	],
	"trailers": [
		{"source": "YouTube", "url": "https://y.example/trailer", "embed": "<iframe/>"}
	]
}`

// watchmodeKeyRecorder collects the apiKey query parameter seen per request.
type watchmodeKeyRecorder struct {
	mu   sync.Mutex
	keys []string
}

func (r *watchmodeKeyRecorder) record(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, key)
	return len(r.keys)
}

func (r *watchmodeKeyRecorder) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.keys))
	copy(out, r.keys)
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

func TestNewWatchmodeClient(t *testing.T) {
	cfg := config.Watchmode{
		APIKey:             "wm-key",
		BaseURL:            "https://api.watchmode.com/v1",
		TimeoutSeconds:     9,
		RateLimitPerSecond: 2,
	}

	client := NewWatchmodeClient(cfg)
	if client == nil {
		t.Fatal("NewWatchmodeClient returned nil")
	}
	if client.baseURL != "https://api.watchmode.com/v1" {
		t.Errorf("baseURL = %q, want config value", client.baseURL)
	}
	if len(client.apiKeys) != 1 || client.apiKeys[0] != "wm-key" {
		t.Errorf("apiKeys = %v, want [wm-key]", client.apiKeys)
	}
	if client.client == nil || client.rateLimiter == nil {
		t.Error("expected http client and rate limiter to be initialised")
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

func TestWatchmodeClient_SearchByTMDBID_Success(t *testing.T) {
	var gotPath, gotAPIKey, gotTMDBID string
	var gotQueryKeys []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.URL.Query().Get("apiKey")
		gotTMDBID = r.URL.Query().Get("tmdb_id")
		for k := range r.URL.Query() {
			gotQueryKeys = append(gotQueryKeys, k)
		}
		if _, err := w.Write([]byte(watchmodeTitleJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	resp, err := newWatchmodeTestClient(server.URL, "wm-key").SearchByTMDBID(context.Background(), 24929)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotPath != "/title/search" {
		t.Errorf("path = %q, want /title/search", gotPath)
	}
	if gotAPIKey != "wm-key" {
		t.Errorf("apiKey = %q, want wm-key", gotAPIKey)
	}
	if gotTMDBID != "24929" {
		t.Errorf("tmdb_id = %q, want 24929", gotTMDBID)
	}
	// No country/region filter is silently applied by the client.
	if len(gotQueryKeys) != 2 {
		t.Errorf("query keys = %v, want exactly apiKey and tmdb_id", gotQueryKeys)
	}

	if resp == nil {
		t.Fatal("expected response, got nil")
	}
	if resp.ID != 42 || resp.Title != "The Gate" || resp.Year != 1987 {
		t.Errorf("identity fields wrong: %+v", resp)
	}
	if resp.IMDbID != "tt0093075" || resp.TMDbID != 24929 {
		t.Errorf("id fields wrong: %+v", resp)
	}
	if resp.Type != "movie" || resp.Runtime != 85 || resp.Rating != "6.7" {
		t.Errorf("classification fields wrong: %+v", resp)
	}
	if resp.PosterURL == "" || resp.BackdropURL == "" || resp.Overview == "" {
		t.Errorf("artwork/overview fields wrong: %+v", resp)
	}
	if len(resp.Genres) != 2 || resp.Genres[0] != "Horror" {
		t.Errorf("genres = %v", resp.Genres)
	}
	if len(resp.Countries) != 2 || resp.Countries[0] != "US" {
		t.Errorf("countries = %v", resp.Countries)
	}
	if resp.ReleaseDate != "1987-05-15" {
		t.Errorf("release_date = %q", resp.ReleaseDate)
	}
	if len(resp.Sources) != 1 || resp.Sources[0].SourceName != "Netflix" || resp.Sources[0].Quality != "HD" {
		t.Errorf("sources = %+v", resp.Sources)
	}
	if len(resp.Trailers) != 1 || resp.Trailers[0].Embed != "<iframe/>" {
		t.Errorf("trailers = %+v", resp.Trailers)
	}
	if resp.ExternalIDs["imdb"] != "tt0093075" {
		t.Errorf("external_ids = %+v", resp.ExternalIDs)
	}
}

func TestWatchmodeClient_SearchByTMDBID_RotatesKeyOn401(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("apiKey")
		rec.record(key)
		if key == "dead-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if _, err := w.Write([]byte(watchmodeTitleJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "dead-key", "live-key")
	resp, err := client.SearchByTMDBID(context.Background(), 24929)
	if err != nil {
		t.Fatalf("expected rotation to succeed, got %v", err)
	}
	if resp == nil || resp.Title != "The Gate" {
		t.Fatalf("expected parsed response after rotation, got %+v", resp)
	}

	keys := rec.seen()
	if len(keys) != 2 {
		t.Fatalf("requests = %v, want 2 (one per key)", keys)
	}
	if keys[0] != "dead-key" || keys[1] != "live-key" {
		t.Errorf("rotation order = %v, want [dead-key live-key]", keys)
	}
}

func TestWatchmodeClient_SearchByTMDBID_RotatesKeyOn403(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("apiKey")
		rec.record(key)
		if key != "third-key" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if _, err := w.Write([]byte(watchmodeTitleJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "k1", "k2", "third-key")
	if _, err := client.SearchByTMDBID(context.Background(), 24929); err != nil {
		t.Fatalf("expected third key to succeed, got %v", err)
	}

	keys := rec.seen()
	if len(keys) != 3 {
		t.Fatalf("requests = %v, want 3", keys)
	}
	if keys[2] != "third-key" {
		t.Errorf("last key = %q, want third-key", keys[2])
	}
}

func TestWatchmodeClient_SearchByTMDBID_RotatesKeyOn429(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("apiKey")
		rec.record(key)
		if key == "throttled-key" {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if _, err := w.Write([]byte(watchmodeTitleJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "throttled-key", "fresh-key")
	resp, err := client.SearchByTMDBID(context.Background(), 24929)
	if err != nil {
		t.Fatalf("429 must rotate to the next key, got error: %v", err)
	}
	if resp == nil || resp.ID != 42 {
		t.Fatalf("expected payload from the fresh key, got %+v", resp)
	}

	keys := rec.seen()
	if len(keys) != 2 {
		t.Fatalf("requests = %v, want 2 (rate limit must retry, not abort)", keys)
	}
	if keys[1] != "fresh-key" {
		t.Errorf("retry key = %q, want fresh-key", keys[1])
	}
}

func TestWatchmodeClient_SearchByTMDBID_AllKeysExhausted(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r.URL.Query().Get("apiKey"))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "a", "b", "c")
	resp, err := client.SearchByTMDBID(context.Background(), 24929)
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
		rec.record(r.URL.Query().Get("apiKey"))
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "k1", "k2", "k3")
	resp, err := client.SearchByTMDBID(context.Background(), 24929)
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

func TestWatchmodeClient_SearchByTMDBID_NotFound(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r.URL.Query().Get("apiKey"))
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "k1", "k2")
	resp, err := client.SearchByTMDBID(context.Background(), 12345)
	if err == nil {
		t.Fatal("expected error on 404")
	}
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if !strings.Contains(err.Error(), "status 404") {
		t.Errorf("error = %q, want status 404", err.Error())
	}
	if keys := rec.seen(); len(keys) != 1 {
		t.Errorf("requests = %v, want 1 (404 must not rotate keys)", keys)
	}
}

func TestWatchmodeClient_SearchByTMDBID_MalformedJSON(t *testing.T) {
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r.URL.Query().Get("apiKey"))
		if _, err := w.Write([]byte(`{"title": "The Gate", "sources": [`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	client := newWatchmodeTestClient(server.URL, "k1", "k2")
	resp, err := client.SearchByTMDBID(context.Background(), 24929)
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

func TestWatchmodeClient_SearchByTMDBID_ContextCancelledDoesNotRotate(t *testing.T) {
	release := make(chan struct{})
	rec := &watchmodeKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r.URL.Query().Get("apiKey"))
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	client := newWatchmodeTestClient(server.URL, "k1", "k2")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	resp, err := client.SearchByTMDBID(ctx, 24929)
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
	resp, err := client.SearchByTMDBID(context.Background(), 24929)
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
	if err := json.Unmarshal([]byte(watchmodeTitleJSON), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	movie := resp.ToMovie()
	if movie == nil {
		t.Fatal("ToMovie returned nil")
	}
	if movie.CanonicalTitle != "The Gate" || movie.OriginalTitle != "The Gate" {
		t.Errorf("titles wrong: %+v", movie)
	}
	if movie.Year != 1987 || movie.Runtime != 85 || movie.Rating != "6.7" {
		t.Errorf("basic fields wrong: %+v", movie)
	}
	if movie.Plot != "Kids open a gate to a demon realm." {
		t.Errorf("plot = %q", movie.Plot)
	}
	if movie.PosterPath != "https://cdn.watchmode.com/posters/42.jpg" {
		t.Errorf("poster = %q", movie.PosterPath)
	}
	if movie.BackdropPath != "https://cdn.watchmode.com/backdrops/42.jpg" {
		t.Errorf("backdrop = %q", movie.BackdropPath)
	}
	if movie.TMDBID != 24929 || movie.IMDBID != "tt0093075" {
		t.Errorf("ids wrong: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
	if len(movie.Genres) != 2 || movie.ReleaseDate != "1987-05-15" {
		t.Errorf("genres/release wrong: %+v", movie)
	}
	// Countries are carried through verbatim; the client applies no filtering.
	if len(movie.OriginCountry) != 2 || movie.OriginCountry[0] != "US" || movie.OriginCountry[1] != "CA" {
		t.Errorf("origin countries = %v, want [US CA]", movie.OriginCountry)
	}
	providers, ok := movie.WatchProviders["Netflix"]
	if !ok || len(providers) != 1 || providers[0] != "Netflix" {
		t.Errorf("watch providers = %v, want Netflix mapped to its display name", movie.WatchProviders)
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
	if len(movie.WatchProviders) != 0 {
		t.Errorf("watch providers = %v, want empty map for no sources", movie.WatchProviders)
	}
}

func TestWatchmodeResponse_ToMovie_MultipleSourcesSameProvider(t *testing.T) {
	resp := WatchmodeResponse{
		Title: "Multi",
		Sources: []WatchmodeSource{
			{SourceName: "Amazon", DisplayName: "Amazon Prime", Type: "sub"},
			{SourceName: "Amazon", DisplayName: "Amazon Rent", Type: "rent"},
			{SourceName: "Netflix", DisplayName: "Netflix", Type: "sub"},
		},
	}
	movie := resp.ToMovie()
	if len(movie.WatchProviders["Amazon"]) != 2 {
		t.Errorf("Amazon offers = %v, want both purchase options grouped", movie.WatchProviders["Amazon"])
	}
	if len(movie.WatchProviders["Netflix"]) != 1 {
		t.Errorf("Netflix offers = %v, want one", movie.WatchProviders["Netflix"])
	}
}
