package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"llm-catalog/internal/config"
)

// ============================================================================
// Trakt Client Tests
//
// Real httptest.NewServer sockets; the production client and its key rotation
// loop are what run. Keys are supplied directly because config.Trakt carries a
// single client_id today.
//
// The contract these tests pin is the live one:
//   GET /search/tmdb/{tmdb_id}?type=movie&extended=full   → [{type,score,movie}]
//   GET /movies/{slug}?extended=full                      → movie object
// with headers trakt-api-key + trakt-api-version: 2 on every request.
// ============================================================================

// traktMovieJSON is the nested movie object as it appears inside a
// /search/tmdb/{id} result.
const traktMovieJSON = `{
	"title": "The Gate",
	"year": 1987,
	"ids": {"trakt": 1234, "slug": "the-gate-1987", "imdb": "tt0093075", "tmdb": 24929, "tvdb": 0},
	"overview": "Kids open a gate to a demon realm.",
	"tagline": "There is no way out.",
	"runtime": 85,
	"released": "1987-05-15",
	"language": "en",
	"genres": ["horror", "fantasy"],
	"trailer": "https://youtube.com/watch?v=abc",
	"homepage": "https://example.com/the-gate",
	"rating": 6.7,
	"votes": 4321,
	"community_rating": {"rating": 6.9, "votes": 120, "based_on": 1000}
}`

// traktSearchJSON is a realistic GET /search/tmdb/24929?type=movie&extended=full
// response: an array envelope with the media object nested under "movie".
const traktSearchJSON = `[
	{"type": "movie", "score": 100, "movie": ` + traktMovieJSON + `}
]`

type traktKeyRecorder struct {
	mu       sync.Mutex
	keys     []string
	headers  []http.Header
	paths    []string
	requests int
}

func (r *traktKeyRecorder) record(req *http.Request) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, req.Header.Get("trakt-api-key"))
	r.headers = append(r.headers, req.Header.Clone())
	r.paths = append(r.paths, req.URL.RequestURI())
	r.requests++
	return len(r.keys)
}

func (r *traktKeyRecorder) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.keys))
	copy(out, r.keys)
	return out
}

func (r *traktKeyRecorder) firstHeader() http.Header {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.headers) == 0 {
		return http.Header{}
	}
	return r.headers[0]
}

func (r *traktKeyRecorder) firstRequestURI() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.paths) == 0 {
		return ""
	}
	return r.paths[0]
}

func newTraktTestClient(baseURL string, keys ...string) *TraktClient {
	cfg := config.Trakt{
		ClientID:           keys[0],
		ClientSecret:       "secret-not-sent",
		BaseURL:            baseURL,
		TimeoutSeconds:     5,
		RateLimitPerSecond: 1000,
	}
	client := NewTraktClient(cfg)
	client.apiKeys = append([]string(nil), keys...)
	client.keyIndex = 0
	return client
}

func TestNewTraktClient(t *testing.T) {
	cfg := config.Trakt{
		ClientID:           "trakt-id",
		ClientSecret:       "trakt-secret",
		BaseURL:            "https://api.trakt.tv/",
		TimeoutSeconds:     7,
		RateLimitPerSecond: 2,
	}

	client := NewTraktClient(cfg)
	if client == nil {
		t.Fatal("NewTraktClient returned nil")
	}
	// A trailing slash in config must not produce "//search/tmdb/..." on the wire.
	if client.baseURL != "https://api.trakt.tv" {
		t.Errorf("baseURL = %q, want the trailing slash trimmed", client.baseURL)
	}
	if len(client.apiKeys) != 1 || client.apiKeys[0] != "trakt-id" {
		t.Errorf("apiKeys = %v, want [trakt-id]", client.apiKeys)
	}
	if client.client == nil || client.rateLimiter == nil {
		t.Error("expected http client and rate limiter to be initialised")
	}
}

func TestNewTraktClient_EmptyCIDStillUsable(t *testing.T) {
	client := NewTraktClient(config.Trakt{BaseURL: "https://x", TimeoutSeconds: 1, RateLimitPerSecond: 1})
	if len(client.apiKeys) != 1 {
		t.Fatalf("apiKeys = %v, want one placeholder so rotation cannot divide by zero", client.apiKeys)
	}
}

func TestTraktClient_NextAPIKey_RoundRobin(t *testing.T) {
	client := newTraktTestClient("https://x", "a", "b")

	var got []string
	for i := 0; i < 5; i++ {
		got = append(got, client.nextAPIKey())
	}
	if strings.Join(got, ",") != "a,b,a,b,a" {
		t.Errorf("rotation = %v, want a,b,a,b,a", got)
	}
}

// TestTraktClient_GetMovie_UsesTMDBIdLookup is the regression test for the bug
// that made Trakt return HTTP 404 on every request: the enricher passes a TMDB
// id, and the client used to request /movies/{tmdb_id}, which is the *Trakt* id
// namespace. Trakt resolves a TMDB id only through /search/tmdb/{id}.
func TestTraktClient_GetMovie_UsesTMDBIdLookup(t *testing.T) {
	rec := &traktKeyRecorder{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if _, err := w.Write([]byte(traktSearchJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "trakt-id").GetMovie(context.Background(), 24929)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantPath := "/search/tmdb/24929"
	if got := rec.firstRequestURI(); !strings.HasPrefix(got, wantPath+"?") {
		t.Errorf("request URI = %q, want %s?type=movie&extended=full", got, wantPath)
	} else {
		for _, want := range []string{"type=movie", "extended=full"} {
			if !strings.Contains(got, want) {
				t.Errorf("request URI %q is missing %q", got, want)
			}
		}
	}

	hdr := rec.firstHeader()
	if hdr.Get("trakt-api-key") != "trakt-id" {
		t.Errorf("trakt-api-key = %q, want trakt-id", hdr.Get("trakt-api-key"))
	}
	if hdr.Get("trakt-api-version") != "2" {
		t.Errorf("trakt-api-version = %q, want 2", hdr.Get("trakt-api-version"))
	}
	if hdr.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", hdr.Get("Content-Type"))
	}
	// The client secret is never sent on reads.
	if hdr.Get("Authorization") != "" {
		t.Errorf("unexpected Authorization header: %q", hdr.Get("Authorization"))
	}

	if movie == nil {
		t.Fatal("expected the nested movie object to be unwrapped, got nil")
	}
	if movie.Title != "The Gate" || movie.Year != 1987 || movie.Runtime != 85 {
		t.Errorf("core fields wrong: %+v", movie)
	}
	if movie.Overview == "" || movie.Tagline == "" || movie.Language != "en" {
		t.Errorf("text fields wrong: %+v", movie)
	}
	if movie.Released != "1987-05-15" {
		t.Errorf("released = %q", movie.Released)
	}
	if len(movie.Genres) != 2 || movie.Genres[0] != "horror" {
		t.Errorf("genres = %v", movie.Genres)
	}
	if movie.Rating != 6.7 || movie.Votes != 4321 {
		t.Errorf("rating/votes wrong: %+v", movie)
	}
	if movie.CommunityRating.Rating != 6.9 || movie.CommunityRating.BasedOn != 1000 {
		t.Errorf("community rating wrong: %+v", movie.CommunityRating)
	}
	if movie.IDs.Trakt != 1234 || movie.IDs.Slug != "the-gate-1987" {
		t.Errorf("ids wrong: %+v", movie.IDs)
	}
	if movie.IDs.IMDB != "tt0093075" || movie.IDs.TMDB != 24929 {
		t.Errorf("external ids wrong: %+v", movie.IDs)
	}
	if movie.Trailer == "" || movie.Homepage == "" {
		t.Errorf("trailer/homepage wrong: %+v", movie)
	}
}

// TestTraktClient_GetMovie_EmptySearchIsNotAnError pins Trakt's documented
// behaviour for an unknown id: 200 plus an empty array. That is a "no match",
// not a provider failure, so it must not trip cooldown bookkeeping.
func TestTraktClient_GetMovie_EmptySearchIsNotAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`[]`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "trakt-id").GetMovie(context.Background(), 999999999)
	if err != nil {
		t.Fatalf("empty search result must not be an error, got %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie for no results, got %+v", movie)
	}
}

func TestTraktClient_GetMovie_RotatesKeyOn401(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.Header.Get("trakt-api-key") == "revoked" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if _, err := w.Write([]byte(traktSearchJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "revoked", "valid").GetMovie(context.Background(), 24929)
	if err != nil {
		t.Fatalf("expected rotation to succeed, got %v", err)
	}
	if movie == nil || movie.Title != "The Gate" {
		t.Fatalf("expected parsed movie, got %+v", movie)
	}

	keys := rec.seen()
	if len(keys) != 2 || keys[0] != "revoked" || keys[1] != "valid" {
		t.Errorf("key sequence = %v, want [revoked valid]", keys)
	}
}

func TestTraktClient_GetMovie_RotatesKeyOn403(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.Header.Get("trakt-api-key") != "good" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if _, err := w.Write([]byte(traktSearchJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	if _, err := newTraktTestClient(server.URL, "bad1", "good").GetMovie(context.Background(), 24929); err != nil {
		t.Fatalf("expected second key to succeed, got %v", err)
	}
	if keys := rec.seen(); len(keys) != 2 || keys[1] != "good" {
		t.Errorf("key sequence = %v, want [bad1 good]", keys)
	}
}

func TestTraktClient_GetMovie_RotatesKeyOn429(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.Header.Get("trakt-api-key") == "quota-hit" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if _, err := w.Write([]byte(traktSearchJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "quota-hit", "spare").GetMovie(context.Background(), 24929)
	if err != nil {
		t.Fatalf("429 must rotate to the next key, got error: %v", err)
	}
	if movie == nil || movie.IDs.Trakt != 1234 {
		t.Fatalf("expected payload from the spare key, got %+v", movie)
	}

	keys := rec.seen()
	if len(keys) != 2 || keys[1] != "spare" {
		t.Errorf("key sequence = %v, want [quota-hit spare]", keys)
	}
}

func TestTraktClient_GetMovie_AllKeysExhausted(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "a", "b").GetMovie(context.Background(), 24929)
	if err == nil {
		t.Fatal("expected error once all keys are rejected")
	}
	if movie != nil {
		t.Errorf("expected nil movie, got %+v", movie)
	}
	if !strings.Contains(err.Error(), "failed after 2 key attempts") {
		t.Errorf("error = %q, want it to report 2 exhausted attempts", err.Error())
	}
	if !strings.Contains(err.Error(), "status 401") {
		t.Errorf("error = %q, want the last status preserved", err.Error())
	}
	if keys := rec.seen(); len(keys) != 2 {
		t.Errorf("requests = %v, want exactly 2", keys)
	}
	// The failure must stay a providerStatusError so cooldown logic can classify it.
	if !isRetryableKeyError(&providerStatusError{provider: "trakt", code: 401}) {
		t.Error("401 must be classified as a retryable key error")
	}
}

func TestTraktClient_GetMovie_NoRotationOn500(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	if _, err := newTraktTestClient(server.URL, "a", "b", "c").GetMovie(context.Background(), 24929); err == nil {
		t.Fatal("expected error on 500")
	} else if !strings.Contains(err.Error(), "trakt status 500") {
		t.Errorf("error = %q, want trakt status 500", err.Error())
	}
	if keys := rec.seen(); len(keys) != 1 {
		t.Errorf("requests = %v, want 1 (500 must not rotate keys)", keys)
	}
}

func TestTraktClient_GetMovie_NotFound(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "a", "b").GetMovie(context.Background(), 99999)
	if err == nil {
		t.Fatal("expected error on 404")
	}
	if movie != nil {
		t.Errorf("expected nil movie, got %+v", movie)
	}
	if !strings.Contains(err.Error(), "status 404") {
		t.Errorf("error = %q, want status 404", err.Error())
	}
	if keys := rec.seen(); len(keys) != 1 {
		t.Errorf("requests = %v, want 1 (404 must not rotate keys)", keys)
	}
}

func TestTraktClient_GetMovie_MalformedJSON(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if _, err := w.Write([]byte(`[{"type": "movie", "movie": {"title": "The Gate", "ids": {`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "a", "b").GetMovie(context.Background(), 24929)
	if err == nil {
		t.Fatal("expected decode error")
	}
	if movie != nil {
		t.Errorf("expected nil movie, got %+v", movie)
	}
	if !strings.Contains(err.Error(), "decode trakt") {
		t.Errorf("error = %q, want decode trakt", err.Error())
	}
	if keys := rec.seen(); len(keys) != 1 {
		t.Errorf("requests = %v, want 1 (decode failure must not rotate keys)", keys)
	}
}

func TestTraktClient_GetMovieBySlug_Success(t *testing.T) {
	var gotURI, gotAPIKey, gotVersion string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.URL.RequestURI()
		gotAPIKey = r.Header.Get("trakt-api-key")
		gotVersion = r.Header.Get("trakt-api-version")
		if _, err := w.Write([]byte(traktMovieJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newTraktTestClient(server.URL, "trakt-id").GetMovieBySlug(context.Background(), "the-gate-1987")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotURI != "/movies/the-gate-1987?extended=full" {
		t.Errorf("request URI = %q, want /movies/the-gate-1987?extended=full", gotURI)
	}
	if gotAPIKey != "trakt-id" || gotVersion != "2" {
		t.Errorf("headers wrong: key=%q version=%q", gotAPIKey, gotVersion)
	}
	if movie == nil || movie.Title != "The Gate" {
		t.Fatalf("expected parsed movie, got %+v", movie)
	}
}

func TestTraktClient_GetMovieBySlug_EscapesSlug(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		if _, err := w.Write([]byte(traktMovieJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	if _, err := newTraktTestClient(server.URL, "trakt-id").GetMovieBySlug(context.Background(), "odd slug"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPath != "/movies/odd%20slug" {
		t.Errorf("path = %q, want the slug escaped", gotPath)
	}
}

func TestTraktClient_GetMovieBySlug_RotatesKeyOn401(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.Header.Get("trakt-api-key") == "stale" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if _, err := w.Write([]byte(traktMovieJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	if _, err := newTraktTestClient(server.URL, "stale", "fresh").GetMovieBySlug(context.Background(), "the-gate-1987"); err != nil {
		t.Fatalf("expected rotation to succeed, got %v", err)
	}
	if keys := rec.seen(); len(keys) != 2 || keys[1] != "fresh" {
		t.Errorf("key sequence = %v, want [stale fresh]", keys)
	}
}

func TestTraktClient_GetMovieBySlug_RotatesKeyOn429(t *testing.T) {
	rec := &traktKeyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.Header.Get("trakt-api-key") == "throttled" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if _, err := w.Write([]byte(traktMovieJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	if _, err := newTraktTestClient(server.URL, "throttled", "ok").GetMovieBySlug(context.Background(), "the-gate-1987"); err != nil {
		t.Fatalf("429 must rotate for slug lookups too, got %v", err)
	}
	if keys := rec.seen(); len(keys) != 2 || keys[1] != "ok" {
		t.Errorf("key sequence = %v, want [throttled ok]", keys)
	}
}

func TestTraktClient_GetMovieBySlug_AllKeysExhausted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	if _, err := newTraktTestClient(server.URL, "a", "b").GetMovieBySlug(context.Background(), "x"); err == nil {
		t.Fatal("expected error on exhausted keys")
	} else if !strings.Contains(err.Error(), "failed after 2 key attempts") {
		t.Errorf("error = %q, want 2 exhausted attempts", err.Error())
	}
}

func TestTraktMovie_ToMovie(t *testing.T) {
	var tm TraktMovie
	if err := json.Unmarshal([]byte(traktMovieJSON), &tm); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	movie := tm.ToMovie()
	if movie == nil {
		t.Fatal("ToMovie returned nil")
	}
	if movie.CanonicalTitle != "The Gate" || movie.OriginalTitle != "The Gate" {
		t.Errorf("titles wrong: %+v", movie)
	}
	if movie.Year != 1987 || movie.Runtime != 85 {
		t.Errorf("basic fields wrong: %+v", movie)
	}
	if movie.Plot != "Kids open a gate to a demon realm." || movie.Tagline != "There is no way out." {
		t.Errorf("plot/tagline wrong: %+v", movie)
	}
	if movie.Language != "en" || movie.ReleaseDate != "1987-05-15" {
		t.Errorf("language/release wrong: %+v", movie)
	}
	if movie.TMDBID != 24929 || movie.IMDBID != "tt0093075" {
		t.Errorf("ids wrong: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
	if movie.Rating != "6.7" {
		t.Errorf("rating = %q, want 6.7 formatted to one decimal", movie.Rating)
	}
	if movie.ScoreIMDB != 6.7 {
		t.Errorf("ScoreIMDB = %v, want 6.7", movie.ScoreIMDB)
	}
}

// TestTraktMovie_ToMovie_ZeroRating pins that an unrated movie leaves Rating
// empty rather than "0.0", which the enricher would otherwise copy over a real
// score from another provider.
func TestTraktMovie_ToMovie_ZeroRating(t *testing.T) {
	tm := TraktMovie{Title: "Unrated", Year: 2001, Rating: 0}
	movie := tm.ToMovie()
	if movie.ScoreIMDB != 0 {
		t.Errorf("ScoreIMDB = %v, want 0", movie.ScoreIMDB)
	}
	if movie.Rating != "" {
		t.Errorf("rating = %q, want empty for an unrated movie", movie.Rating)
	}
	if movie.TMDBID != 0 || movie.IMDBID != "" {
		t.Errorf("absent ids must stay empty: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
}
