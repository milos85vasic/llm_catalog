package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"llm-catalog/internal/config"
)

// ============================================================================
// Simkl Client Tests
//
// Real httptest.NewServer sockets. Simkl authenticates with a single client-id
// (no key rotation loop in the client), so these tests pin the failure contract
// exactly: one request, one clean error, no panic, no retry storm.
// ============================================================================

const simklMovieJSON = `[
	{
		"title": "The Gate",
		"year": 1987,
		"overview": "Kids open a gate to a demon realm.",
		"tagline": "There is no way out.",
		"runtime": 85,
		"released": "1987-05-15",
		"language": "en",
		"genres": ["Horror", "Fantasy"],
		"trailer": "https://youtube.com/watch?v=abc",
		"homepage": "https://example.com/the-gate",
		"rating": 6.7,
		"votes": 4321,
		"ids": {"simkl": 999, "imdb": "tt0093075", "tmdb": 24929, "tvdb": 0, "trakt": 1234, "slug": "the-gate-1987"}
	},
	{
		"title": "The Gate II",
		"year": 1990,
		"ids": {"simkl": 1000, "imdb": "tt0099633", "tmdb": 24930}
	}
]`

func newSimklTestClient(baseURL string) *SimklClient {
	return NewSimklClient(config.Simkl{
		ClientID:           "simkl-client-id",
		ClientSecret:       "simkl-client-secret",
		BaseURL:            baseURL,
		TimeoutSeconds:     5,
		RateLimitPerSecond: 1000,
	})
}

func TestNewSimklClient(t *testing.T) {
	cfg := config.Simkl{
		ClientID:           "cid",
		ClientSecret:       "csecret",
		BaseURL:            "https://api.simkl.com",
		TimeoutSeconds:     6,
		RateLimitPerSecond: 3,
	}

	client := NewSimklClient(cfg)
	if client == nil {
		t.Fatal("NewSimklClient returned nil")
	}
	if client.baseURL != "https://api.simkl.com" {
		t.Errorf("baseURL = %q, want config value", client.baseURL)
	}
	if client.clientID != "cid" || client.clientSecret != "csecret" {
		t.Errorf("credentials not wired: id=%q secret=%q", client.clientID, client.clientSecret)
	}
	if client.client == nil || client.rateLimiter == nil {
		t.Error("expected http client and rate limiter to be initialised")
	}
}

func TestSimklClient_SearchMovie_Success(t *testing.T) {
	var gotPath, gotClientID, gotExtended string
	var queryKeys []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotClientID = r.URL.Query().Get("client-id")
		gotExtended = r.URL.Query().Get("extended")
		for k := range r.URL.Query() {
			queryKeys = append(queryKeys, k)
		}
		if _, err := w.Write([]byte(simklMovieJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 24929)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotPath != "/search/movies/24929" {
		t.Errorf("path = %q, want /search/movies/24929", gotPath)
	}
	if gotClientID != "simkl-client-id" {
		t.Errorf("client-id = %q, want configured client id", gotClientID)
	}
	if gotExtended != "full" {
		t.Errorf("extended = %q, want full", gotExtended)
	}
	// Compare as a SET, not a sequence: the query is built from url.Values, whose
	// map iteration order Go deliberately randomises. Asserting the order made this
	// test fail intermittently (roughly one run in eight).
	sort.Strings(queryKeys)
	if strings.Join(queryKeys, ",") != "client-id,extended" {
		t.Errorf("query keys = %v, want exactly [client-id extended]", queryKeys)
	}
	// The client secret is a write-path credential and must never ride a read.
	for _, key := range queryKeys {
		if key == "client_secret" {
			t.Errorf("client secret leaked into query: %v", queryKeys)
		}
	}

	if movie == nil {
		t.Fatal("expected movie, got nil")
	}
	// Simkl returns a list; the client takes the first entry.
	if movie.Title != "The Gate" {
		t.Errorf("title = %q, want first result The Gate", movie.Title)
	}
	if movie.Year != 1987 || movie.Runtime != 85 {
		t.Errorf("basic fields wrong: %+v", movie)
	}
	if movie.Overview == "" || movie.Tagline == "" || movie.Language != "en" || movie.Released != "1987-05-15" {
		t.Errorf("text fields wrong: %+v", movie)
	}
	if len(movie.Genres) != 2 || movie.Genres[0] != "Horror" {
		t.Errorf("genres = %v", movie.Genres)
	}
	if movie.Rating != 6.7 || movie.Votes != 4321 {
		t.Errorf("rating/votes wrong: %+v", movie)
	}
	if movie.IDs.Simkl != 999 || movie.IDs.IMDB != "tt0093075" || movie.IDs.TMDB != 24929 {
		t.Errorf("ids wrong: %+v", movie.IDs)
	}
	if movie.IDs.Trakt != 1234 || movie.IDs.Slug != "the-gate-1987" {
		t.Errorf("cross-provider ids wrong: %+v", movie.IDs)
	}
}

func TestSimklClient_SearchMovie_EmptyResultsIsNilWithoutError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`[]`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 424242)
	if err != nil {
		t.Fatalf("empty result list must not be an error, got %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie for empty results, got %+v", movie)
	}
}

func TestSimklClient_SearchMovie_NullResultsIsNilWithoutError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`null`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 424242)
	if err != nil {
		t.Fatalf("JSON null must decode to no results, got %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie, got %+v", movie)
	}
}

func TestSimklClient_SearchMovie_StatusErrors(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		wantText string
	}{
		// Simkl has no key rotation: every auth/limit failure surfaces on the
		// first request instead of silently burning a second credential.
		{"unauthorized", http.StatusUnauthorized, "simkl status 401"},
		{"forbidden", http.StatusForbidden, "simkl status 403"},
		{"rate limited", http.StatusTooManyRequests, "simkl status 429"},
		{"server error", http.StatusInternalServerError, "simkl status 500"},
		{"bad gateway", http.StatusBadGateway, "simkl status 502"},
		{"not found", http.StatusNotFound, "simkl status 404"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.WriteHeader(tc.status)
			}))
			defer server.Close()

			movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 24929)
			if err == nil {
				t.Fatalf("expected error for status %d", tc.status)
			}
			if movie != nil {
				t.Errorf("expected nil movie on error, got %+v", movie)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantText)
			}
			if requests != 1 {
				t.Errorf("requests = %d, want exactly 1 (no rotation, no retry storm)", requests)
			}
		})
	}
}

func TestSimklClient_SearchMovie_MalformedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`[{"title": "The Gate", "ids":`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 24929)
	if err == nil {
		t.Fatal("expected decode error")
	}
	if movie != nil {
		t.Errorf("expected nil movie, got %+v", movie)
	}
	if !strings.Contains(err.Error(), "decode simkl") {
		t.Errorf("error = %q, want decode simkl", err.Error())
	}
}

func TestSimklClient_SearchMovie_MalformedJSONReturnsErrorNotPanic(t *testing.T) {
	// A JSON object where a list is expected must fail cleanly, not panic.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"title":"The Gate"}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 24929)
	if err == nil {
		t.Fatal("expected decode error for object-instead-of-array payload")
	}
	if movie != nil {
		t.Errorf("expected nil movie, got %+v", movie)
	}
}

func TestSimklClient_SearchMovie_ServerClosed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := server.URL
	server.Close()

	movie, err := newSimklTestClient(url).SearchMovie(context.Background(), 24929)
	if err == nil {
		t.Fatal("expected transport error against a closed server")
	}
	if movie != nil {
		t.Errorf("expected nil movie, got %+v", movie)
	}
	if !strings.Contains(err.Error(), "simkl request") {
		t.Errorf("error = %q, want it wrapped as simkl request", err.Error())
	}
}

func TestSimklMovie_ToMovie(t *testing.T) {
	var list []SimklMovie
	if err := json.Unmarshal([]byte(simklMovieJSON), &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("fixture should hold 2 results, got %d", len(list))
	}

	movie := list[0].ToMovie()
	if movie == nil {
		t.Fatal("ToMovie returned nil")
	}
	if movie.CanonicalTitle != "The Gate" || movie.OriginalTitle != "The Gate" {
		t.Errorf("titles wrong: %+v", movie)
	}
	if movie.Plot == "" || movie.Tagline == "" {
		t.Errorf("plot/tagline wrong: %+v", movie)
	}
	if movie.Year != 1987 || movie.Runtime != 85 {
		t.Errorf("basic fields wrong: %+v", movie)
	}
	if movie.TMDBID != 24929 || movie.IMDBID != "tt0093075" {
		t.Errorf("ids wrong: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
	if movie.Rating != "6.7" || movie.ScoreIMDB != 6.7 {
		t.Errorf("rating mapping wrong: rating=%q score=%v", movie.Rating, movie.ScoreIMDB)
	}
}

func TestSimklMovie_ToMovie_MinimalRecord(t *testing.T) {
	movie := (&SimklMovie{Title: "Bare", Year: 2002}).ToMovie()
	if movie.TMDBID != 0 || movie.IMDBID != "" {
		t.Errorf("absent ids must stay empty: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
	if movie.ScoreIMDB != 0 {
		t.Errorf("ScoreIMDB = %v, want 0", movie.ScoreIMDB)
	}
	if movie.Rating != "0.0" {
		t.Errorf("rating = %q, want 0.0", movie.Rating)
	}
	if len(movie.Genres) != 0 {
		t.Errorf("genres = %v, want empty", movie.Genres)
	}
}
