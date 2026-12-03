package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-catalog/internal/config"
)

// ============================================================================
// Simkl Client Tests
//
// Real httptest.NewServer sockets. Simkl authenticates with a single client id
// (no key rotation loop in the client), so these tests pin the failure contract
// exactly: one clean error, no panic, no retry storm.
//
// The contract these tests pin is the live one, established against
// api.simkl.com:
//
//	GET /redirect?to=simkl&tmdb={id}&type=movie&client_id=&app-name=&app-version=
//	    → 301 with Location: https://simkl.com/movies/{simkl_id}/{slug}
//	GET /movies/{simkl_id}?extended=full&client_id=&app-name=&app-version=
//	    → movie object
//
// plus a User-Agent header on both. Missing app-name / app-version is what
// produced the live HTTP 412 "client_id_failed": the API rejects the request
// before it even looks at the path.
// ============================================================================

// simklMovieJSON is a trimmed real GET /movies/{id}?extended=full payload.
// Note that Simkl sends tmdb and tvdb as JSON strings.
const simklMovieJSON = `{
	"title": "Inception",
	"year": 2010,
	"type": "movie",
	"ids": {
		"simkl": 472214,
		"slug": "inception",
		"tmdb": "27205",
		"imdb": "tt1375666",
		"tvdb": "113",
		"traktslug": "inception-2010",
		"letterboxd": "inception"
	},
	"rank": 20,
	"droprate": "0.1%",
	"poster": "13/134621776735ba40e1",
	"fanart": "12/12560139622dc9c7e6",
	"released": "2010-07-15",
	"runtime": 148,
	"director": "Christopher Nolan",
	"certification": "PG-13",
	"overview": "Cobb, a skilled thief who commits corporate espionage by infiltrating the subconscious of his targets.",
	"genres": ["Action", "Adventure", "Crime", "Science Fiction", "Thriller"],
	"country": "US",
	"language": "EN",
	"original_language": "en",
	"ratings": {
		"simkl": {"rating": 8.6, "votes": 15265},
		"imdb": {"rating": 8.8, "votes": 2889060}
	},
	"trailers": [
		{"name": "Official Trailer", "youtube": "Jvurpf91omw", "size": 1080, "type": "trailer"}
	]
}`

func newSimklTestClient(baseURL string) *SimklClient {
	return NewSimklClient(config.Simkl{
		ClientID:           "simkl-client-id",
		ClientSecret:       "simkl-client-secret",
		BaseURL:            baseURL,
		TimeoutSeconds:     5,
		RateLimitPerSecond: 1000,
	})
}

// simklOKHandler serves the resolve-then-fetch flow.
func simklOKHandler(t *testing.T, redirectTo string, body string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/redirect":
			w.Header().Set("Location", redirectTo)
			w.WriteHeader(http.StatusMovedPermanently)
		case strings.HasPrefix(r.URL.Path, "/movies/"):
			if _, err := w.Write([]byte(body)); err != nil {
				t.Errorf("write response: %v", err)
			}
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestNewSimklClient(t *testing.T) {
	cfg := config.Simkl{
		ClientID:           "cid",
		ClientSecret:       "csecret",
		BaseURL:            "https://api.simkl.com/",
		TimeoutSeconds:     6,
		RateLimitPerSecond: 3,
	}

	client := NewSimklClient(cfg)
	if client == nil {
		t.Fatal("NewSimklClient returned nil")
	}
	if client.baseURL != "https://api.simkl.com" {
		t.Errorf("baseURL = %q, want the trailing slash trimmed", client.baseURL)
	}
	if client.clientID != "cid" || client.clientSecret != "csecret" {
		t.Errorf("credentials not wired: id=%q secret=%q", client.clientID, client.clientSecret)
	}
	if client.client == nil || client.redirectClient == nil || client.rateLimiter == nil {
		t.Error("expected http clients and rate limiter to be initialised")
	}
}

func TestNewSimklClient_EmptyClientIDDoesNotPanic(t *testing.T) {
	// config.Simkl has no app_name / app_version fields yet; an empty client id
	// must still produce a working client (the API answers 412, which is honest),
	// never a panic.
	client := NewSimklClient(config.Simkl{BaseURL: "https://x", TimeoutSeconds: 1, RateLimitPerSecond: 1})
	if client == nil {
		t.Fatal("NewSimklClient returned nil for an empty config")
	}
	if client.baseURL != "https://x" {
		t.Errorf("baseURL = %q", client.baseURL)
	}
}

// TestSimklClient_SearchMovie_ResolvesThenFetches asserts the real two-call
// contract, including the mandatory app identification parameters that were
// missing (and caused HTTP 412 on every request).
func TestSimklClient_SearchMovie_ResolvesThenFetches(t *testing.T) {
	var redirectQuery, movieQuery map[string]string
	var moviePath string
	var redirectUA, movieUA string
	requests := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch {
		case r.URL.Path == "/redirect":
			redirectQuery = flattenQuery(r)
			redirectUA = r.Header.Get("User-Agent")
			w.Header().Set("Location", "https://simkl.com/movies/53992/inception")
			w.WriteHeader(http.StatusMovedPermanently)
		case strings.HasPrefix(r.URL.Path, "/movies/"):
			moviePath = r.URL.Path
			movieQuery = flattenQuery(r)
			movieUA = r.Header.Get("User-Agent")
			if _, err := w.Write([]byte(simklMovieJSON)); err != nil {
				t.Errorf("write response: %v", err)
			}
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 27205)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2 (resolve then fetch)", requests)
	}

	// Resolution call: documented /redirect parameters, client_id spelled with an
	// underscore, plus the app identification pair that was missing.
	wantRedirect := map[string]string{
		"to":          "simkl",
		"tmdb":        "27205",
		"type":        "movie",
		"client_id":   "simkl-client-id",
		"app-name":    simklAppName,
		"app-version": simklAppVersion,
	}
	for key, want := range wantRedirect {
		if got := redirectQuery[key]; got != want {
			t.Errorf("/redirect %s = %q, want %q (query = %v)", key, got, want, redirectQuery)
		}
	}
	if _, ok := redirectQuery["client-id"]; ok {
		t.Error("/redirect must send client_id, not client-id")
	}

	// Details call must use the resolved Simkl id, never the TMDB id.
	if moviePath != "/movies/53992" {
		t.Errorf("details path = %q, want /movies/53992 (the resolved Simkl id)", moviePath)
	}
	for key, want := range map[string]string{
		"extended":    "full",
		"client_id":   "simkl-client-id",
		"app-name":    simklAppName,
		"app-version": simklAppVersion,
	} {
		if got := movieQuery[key]; got != want {
			t.Errorf("/movies %s = %q, want %q (query = %v)", key, got, want, movieQuery)
		}
	}

	if redirectUA != simklUserAgent || movieUA != simklUserAgent {
		t.Errorf("User-Agent = %q / %q, want %q on every request", redirectUA, movieUA, simklUserAgent)
	}

	if movie == nil {
		t.Fatal("expected movie, got nil")
	}
	if movie.Title != "Inception" || movie.Year != 2010 || movie.Runtime != 148 {
		t.Errorf("basic fields wrong: %+v", movie)
	}
	if movie.Overview == "" || movie.Director != "Christopher Nolan" {
		t.Errorf("text fields wrong: %+v", movie)
	}
	if len(movie.Genres) != 5 || movie.Genres[0] != "Action" {
		t.Errorf("genres = %v", movie.Genres)
	}
	if movie.Released != "2010-07-15" || movie.OriginalLanguage != "en" {
		t.Errorf("release/language wrong: %+v", movie)
	}
	// The ids arrive as mixed strings and numbers; both must decode.
	if movie.IDs.Simkl != 472214 || movie.IDs.Trakt != 0 {
		t.Errorf("simkl id wrong: %+v", movie.IDs)
	}
	if movie.IDs.TMDB != 27205 {
		t.Errorf("tmdb id = %d, want 27205 decoded from the JSON string", movie.IDs.TMDB)
	}
	if movie.IDs.TVDB != 113 {
		t.Errorf("tvdb id = %d, want 113 decoded from the JSON string", movie.IDs.TVDB)
	}
	if movie.IDs.IMDB != "tt1375666" || movie.IDs.Slug != "inception" {
		t.Errorf("external ids wrong: %+v", movie.IDs)
	}
	if movie.Ratings.IMDB.Rating != 8.8 || movie.Ratings.Simkl.Rating != 8.6 {
		t.Errorf("ratings wrong: %+v", movie.Ratings)
	}
	if len(movie.Trailers) != 1 || movie.Trailers[0].YouTube != "Jvurpf91omw" {
		t.Errorf("trailers wrong: %+v", movie.Trailers)
	}
}

// TestSimklClient_SearchMovie_UnresolvableID sends the documented "no match"
// shape — a redirect to the bare site root with no /movies/{id} segment.
func TestSimklClient_SearchMovie_UnresolvableID(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Location", "https://simkl.com?client_id=x")
		w.WriteHeader(http.StatusMovedPermanently)
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 999999999)
	if err != nil {
		t.Fatalf("an unresolvable id is a no-match, not an error: %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie, got %+v", movie)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1 (do not fetch details for an unresolved id)", requests)
	}
}

func TestSimklClient_SearchMovie_RedirectToNonMoviePath(t *testing.T) {
	// A TMDB movie id that Simkl files as a show must not be reported as a movie.
	server := httptest.NewServer(simklOKHandler(t, "https://simkl.com/tv/17465/game-of-thrones", simklMovieJSON))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 1399)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie for a non-movie resolution, got %+v", movie)
	}
}

func TestSimklClient_SearchMovie_EmptyArrayIsNilWithoutError(t *testing.T) {
	server := httptest.NewServer(simklOKHandler(t, "https://simkl.com/movies/53992/inception", `[]`))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 27205)
	if err != nil {
		t.Fatalf("empty payload must not be an error, got %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie, got %+v", movie)
	}
}

func TestSimklClient_SearchMovie_NullPayloadIsNilWithoutError(t *testing.T) {
	server := httptest.NewServer(simklOKHandler(t, "https://simkl.com/movies/53992/inception", `null`))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 27205)
	if err != nil {
		t.Fatalf("JSON null must decode to no movie, got %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie, got %+v", movie)
	}
}

func TestSimklClient_SearchMovie_StatusErrors(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		stage    string
		wantText string
	}{
		// 412 is Simkl's own "client_id failed" precondition code, so it must
		// surface as a credential-classified provider error.
		{"precondition failed on redirect", http.StatusPreconditionFailed, "redirect", "simkl status 412"},
		{"precondition failed on movie", http.StatusPreconditionFailed, "movie", "simkl status 412"},
		{"unauthorized", http.StatusUnauthorized, "redirect", "simkl status 401"},
		{"forbidden", http.StatusForbidden, "movie", "simkl status 403"},
		{"rate limited", http.StatusTooManyRequests, "movie", "simkl status 429"},
		{"server error", http.StatusInternalServerError, "redirect", "simkl status 500"},
		{"bad gateway", http.StatusBadGateway, "movie", "simkl status 502"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if tc.stage == "redirect" && r.URL.Path == "/redirect" {
					w.WriteHeader(tc.status)
					return
				}
				if r.URL.Path == "/redirect" {
					w.Header().Set("Location", "https://simkl.com/movies/53992/inception")
					w.WriteHeader(http.StatusMovedPermanently)
					return
				}
				w.WriteHeader(tc.status)
			}))
			defer server.Close()

			movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 27205)
			if err == nil {
				t.Fatalf("expected error for status %d", tc.status)
			}
			if movie != nil {
				t.Errorf("expected nil movie on error, got %+v", movie)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantText)
			}
			if requests != 1 && tc.stage == "redirect" {
				t.Errorf("requests = %d, want 1 for a failing redirect", requests)
			}
		})
	}
}

// TestSimklClient_SearchMovie_412IsCredentialFailure pins that the 412 the live
// scan recorded is reported as a provider status error rather than a silent
// empty success.
func TestSimklClient_SearchMovie_412IsCredentialFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = w.Write([]byte(`{"error":"client_id_failed","code":412,"message":"Your client_id is wrong."}`))
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 27205)
	if err == nil {
		t.Fatal("412 must not be treated as an empty success")
	}
	if movie != nil {
		t.Fatalf("expected nil movie, got %+v", movie)
	}
	// The message must be actionable: a bare "simkl status 412" sends whoever reads
	// the log hunting for a bug in the request instead of at the configuration.
	if !strings.Contains(err.Error(), "client_id_failed") {
		t.Errorf("error must name client_id_failed so it is actionable, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "simkl.client_id") {
		t.Errorf("error must name the setting to fix, got %q", err.Error())
	}
	var statusErr *providerStatusError
	if !errors.As(err, &statusErr) || statusErr.code != http.StatusPreconditionFailed {
		t.Errorf("expected a providerStatusError carrying 412, got %T", err)
	}
	if !isRetryableKeyError(err) {
		t.Error("412 is Simkl's credential rejection code and must be classified as retryable")
	}
}

func TestSimklClient_SearchMovie_RedirectNotFoundIsNoMatch(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 27205)
	if err != nil {
		t.Fatalf("a 404 on the resolver is a no-match, not a provider failure: %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil movie, got %+v", movie)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1", requests)
	}
}

func TestSimklClient_SearchMovie_MalformedJSON(t *testing.T) {
	server := httptest.NewServer(simklOKHandler(t, "https://simkl.com/movies/53992/inception", `{"title": "Inception", "ids":`))
	defer server.Close()

	movie, err := newSimklTestClient(server.URL).SearchMovie(context.Background(), 27205)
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

func TestSimklClient_SearchMovie_ServerClosed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := server.URL
	server.Close()

	movie, err := newSimklTestClient(url).SearchMovie(context.Background(), 27205)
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

func TestSimklMovieIDFromLocation(t *testing.T) {
	tests := map[string]int{
		"https://simkl.com/movies/53992/the-matrix":       53992,
		"https://simkl.com/movies/53992":                  53992,
		"https://simkl.com/movies/53992/the-matrix?x=1":   53992,
		"https://simkl.com?client_id=abc":                 0,
		"https://simkl.com/tv/17465/game-of-thrones":      0,
		"https://simkl.com/anime/40123/foo":               0,
		"https://simkl.com/movies/not-a-number/the-movie": 0,
		"": 0,
	}
	for in, want := range tests {
		if got := simklMovieIDFromLocation(in); got != want {
			t.Errorf("simklMovieIDFromLocation(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestSimklMovie_ToMovie(t *testing.T) {
	var sm SimklMovie
	if err := json.Unmarshal([]byte(simklMovieJSON), &sm); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	movie := sm.ToMovie()
	if movie == nil {
		t.Fatal("ToMovie returned nil")
	}
	if movie.CanonicalTitle != "Inception" || movie.OriginalTitle != "Inception" {
		t.Errorf("titles wrong: %+v", movie)
	}
	if movie.Plot == "" {
		t.Error("plot did not map from overview")
	}
	if movie.Year != 2010 || movie.Runtime != 148 {
		t.Errorf("basic fields wrong: %+v", movie)
	}
	if movie.TMDBID != 27205 || movie.IMDBID != "tt1375666" {
		t.Errorf("ids wrong: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
	// IMDb is preferred over Simkl's own aggregate rating.
	if movie.Rating != "8.8" || movie.ScoreIMDB != 8.8 {
		t.Errorf("rating mapping wrong: rating=%q score=%v", movie.Rating, movie.ScoreIMDB)
	}
	if movie.Language != "EN" {
		t.Errorf("language = %q, want the payload value", movie.Language)
	}
}

func TestSimklMovie_ToMovie_FallsBackToSimklRating(t *testing.T) {
	sm := SimklMovie{
		Title:   "Only Simkl Rated",
		Ratings: SimklRatings{Simkl: SimklRating{Rating: 7.4, Votes: 10}},
	}
	if movie := sm.ToMovie(); movie.Rating != "7.4" {
		t.Errorf("rating = %q, want 7.4 from the simkl block", movie.Rating)
	}
}

// TestSimklMovie_ToMovie_MinimalRecord pins that an unrated record leaves Rating
// empty instead of "0.0", which the enricher would copy over a real score.
func TestSimklMovie_ToMovie_MinimalRecord(t *testing.T) {
	movie := (&SimklMovie{Title: "Bare", Year: 2002}).ToMovie()
	if movie.TMDBID != 0 || movie.IMDBID != "" {
		t.Errorf("absent ids must stay empty: tmdb=%d imdb=%q", movie.TMDBID, movie.IMDBID)
	}
	if movie.ScoreIMDB != 0 {
		t.Errorf("ScoreIMDB = %v, want 0", movie.ScoreIMDB)
	}
	if movie.Rating != "" {
		t.Errorf("rating = %q, want empty when no rating exists", movie.Rating)
	}
	if len(movie.Genres) != 0 {
		t.Errorf("genres = %v, want empty", movie.Genres)
	}
}

func TestSimklIDs_DecodesMixedIDShapes(t *testing.T) {
	// Simkl sends tmdb/tvdb as strings and simkl/trakt as numbers.
	var ids SimklIDs
	payload := `{"simkl": 1, "tmdb": "603", "tvdb": "113", "trakt": 481, "imdb": "tt0133093", "slug": "the-matrix"}`
	if err := json.Unmarshal([]byte(payload), &ids); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if ids.Simkl != 1 || ids.TMDB != 603 || ids.TVDB != 113 || ids.Trakt != 481 {
		t.Errorf("ids = %+v", ids)
	}

	// Empty and null values must decode to zero rather than failing.
	var empty SimklIDs
	if err := json.Unmarshal([]byte(`{"tmdb": "", "tvdb": null}`), &empty); err != nil {
		t.Fatalf("unmarshal empty ids: %v", err)
	}
	if empty.TMDB != 0 || empty.TVDB != 0 {
		t.Errorf("empty ids = %+v, want zeroes", empty)
	}
}

func flattenQuery(r *http.Request) map[string]string {
	out := map[string]string{}
	for key := range r.URL.Query() {
		out[key] = r.URL.Query().Get(key)
	}
	return out
}
