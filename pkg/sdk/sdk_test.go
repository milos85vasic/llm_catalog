// Package sdk_test exercises the public HTTP client against httptest servers that emit
// the same JSON the real handlers in internal/api/v1 emit.
//
// Two rules govern this file:
//
//  1. Every assertion is on the wire - method, path, query, body, headers - or on a
//     decoded value the server really produced. A test that only checks "err == nil"
//     cannot tell a correctly built request from a lucky one.
//  2. Nothing is skipped and nothing touches the network. A skipped test proves nothing,
//     so every case below runs unconditionally.
package sdk_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-catalog/pkg/sdk"
)

// ---------------------------------------------------------------------------
// Test harness
// ---------------------------------------------------------------------------

// recorded is one request exactly as it arrived at the test server.
type recorded struct {
	Method string
	// RequestURI is the raw request target: it preserves percent-escapes, which
	// Path does not, so it is the only place double-escaping is visible.
	RequestURI string
	Path       string
	RawQuery   string
	Query      url.Values
	Header     http.Header
	Body       []byte
}

// recorder is an httptest handler that remembers every request it receives.
//
// Asserting on what the client sent is the whole point of the SDK tests: the response
// body can be right while the request is wrong.
type recorder struct {
	mu       sync.Mutex
	requests []recorded
}

func (rec *recorder) record(r recorded) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.requests = append(rec.requests, r)
}

// count reports how many requests the server received.
func (rec *recorder) count() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.requests)
}

// all returns a copy of every recorded request, safe to read after the calls return.
func (rec *recorder) all() []recorded {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make([]recorded, len(rec.requests))
	copy(out, rec.requests)
	return out
}

// only returns the single request received, failing when there was not exactly one.
func (rec *recorder) only(t *testing.T) recorded {
	t.Helper()
	got := rec.all()
	if len(got) != 1 {
		t.Fatalf("server received %d requests, want exactly 1: %+v", len(got), got)
	}
	return got[0]
}

// newServer starts an httptest server, records every request, then delegates to fn.
func newServer(t *testing.T, fn http.HandlerFunc) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "test server: read request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		rec.record(recorded{
			Method:     r.Method,
			RequestURI: r.RequestURI,
			Path:       r.URL.Path,
			RawQuery:   r.URL.RawQuery,
			Query:      r.URL.Query(),
			Header:     r.Header.Clone(),
			Body:       body,
		})
		// Hand the handler the body the client actually sent.
		r.Body = io.NopCloser(bytes.NewReader(body))
		fn(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// newClient builds a client for baseURL and fails the test if construction fails.
func newClient(t *testing.T, baseURL string, opts ...sdk.Option) *sdk.Client {
	t.Helper()
	c, err := sdk.New(baseURL, opts...)
	if err != nil {
		t.Fatalf("sdk.New(%q): %v", baseURL, err)
	}
	return c
}

// writeJSON replies the way gin does: a JSON body with a JSON content type.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// asAPIError extracts the *sdk.APIError from err, failing the test when err carries none.
func asAPIError(t *testing.T, err error) *sdk.APIError {
	t.Helper()
	if err == nil {
		t.Fatal("got nil error, want an *sdk.APIError")
	}
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not an *sdk.APIError", err)
	}
	return apiErr
}

// ---------------------------------------------------------------------------
// Fixtures - copied from what internal/api/v1 actually emits
// ---------------------------------------------------------------------------

// moviesEnvelopeJSON is the shape of HandleListMovies: a bare envelope with no "query".
const moviesEnvelopeJSON = `{
  "movies": [
    {
      "id": 42,
      "canonical_title": "Blade Runner 2049",
      "year": 2017,
      "tmdb_id": 335984,
      "imdb_id": "tt1856101",
      "total_versions": 2,
      "plot": "A young blade runner unearths a secret.",
      "poster_path": "/poster-42.jpg",
      "backdrop_path": "/backdrop-42.jpg",
      "score_imdb": 8.0,
      "score_rotten_tomatoes": 88,
      "score_metacritic": 81,
      "enrichment_status": "complete"
    },
    {
      "id": 43,
      "canonical_title": "Dune",
      "year": 2021,
      "tmdb_id": 438631,
      "imdb_id": "tt1160419",
      "total_versions": 1,
      "plot": "Paul Atreides travels to Arrakis.",
      "poster_path": "",
      "backdrop_path": "",
      "score_imdb": 8.0,
      "score_rotten_tomatoes": 83,
      "score_metacritic": 74,
      "enrichment_status": "pending"
    }
  ],
  "count": 2,
  "limit": 2,
  "offset": 10
}`

// searchEnvelopeJSON is the shape of HandleSearchMovies: same envelope plus "query",
// and deliberately no "limit"/"offset" keys, which the search handler never sets.
const searchEnvelopeJSON = `{
  "query": "Runner",
  "movies": [
    {
      "id": 42,
      "canonical_title": "Blade Runner 2049",
      "year": 2017,
      "tmdb_id": 335984,
      "imdb_id": "tt1856101",
      "total_versions": 2,
      "plot": "A young blade runner unearths a secret.",
      "poster_path": "/poster-42.jpg",
      "backdrop_path": "/backdrop-42.jpg",
      "score_imdb": 8.0,
      "score_rotten_tomatoes": 88,
      "score_metacritic": 81,
      "enrichment_status": "complete"
    }
  ],
  "count": 1
}`

// nullMoviesEnvelopeJSON is what gin emits for an empty result set: the Go slice is nil
// and encodes as JSON null, not as [].
const nullMoviesEnvelopeJSON = `{"movies": null, "count": 0, "limit": 50, "offset": 0}`

// versionJSON is one VersionInfo as HandleGetMovieVersions emits it.
const versionJSON = `{
  "id": 700,
  "movie_id": 42,
  "endpoint_id": "nas-1",
  "directory_path": "/media/movies/Blade Runner 2049 (2017)",
  "file_path": "/media/movies/Blade Runner 2049 (2017)/BR2049.2160p.mkv",
  "remote_url": "smb://nas-1/movies/BR2049.2160p.mkv",
  "quality": "2160p",
  "quality_label": "4K HDR",
  "quality_score": 95,
  "subtitle_languages": "en,fr,de",
  "cover_path": "/assets/covers/42.jpg",
  "thumbnail_low_path": "/assets/thumbs/700-low.jpg",
  "thumbnail_high_path": "/assets/thumbs/700-high.jpg",
  "frame_paths": "/assets/frames/700-1.jpg,/assets/frames/700-2.jpg",
  "video_codec": "hevc",
  "video_profile": "Main 10",
  "video_bitrate": 51234567,
  "video_framerate": 23.976,
  "video_resolution": "3840x2160",
  "video_hdr": "HDR10",
  "container_format": "matroska",
  "overall_bitrate": 54000000,
  "duration_seconds": 9834.5,
  "fingerprint": "sha256:abc123",
  "processing_status": "complete",
  "analyzed_at": "2024-05-01T12:00:00Z"
}`

// movieDetailJSON is the full MovieDetail from HandleGetMovie, including two nested
// versions: one analysed (analyzed_at is a timestamp) and one not (analyzed_at is null).
const movieDetailJSON = `{
  "id": 42,
  "canonical_title": "Blade Runner 2049",
  "original_title": "Blade Runner 2049",
  "year": 2017,
  "tmdb_id": 335984,
  "imdb_id": "tt1856101",
  "plot": "A young blade runner unearths a secret.",
  "tagline": "There is an order to things.",
  "language": "en",
  "origin_country": ["US", "GB", "CA"],
  "genres": ["Science Fiction", "Drama"],
  "keywords": ["dystopia", "sequel", "replicant"],
  "cast": [
    {"name": "Ryan Gosling", "character": "K", "order": 0, "profile_path": "/people/gosling.jpg"},
    {"name": "Harrison Ford", "character": "Rick Deckard", "order": 1, "profile_path": ""}
  ],
  "crew": [
    {"name": "Denis Villeneuve", "department": "Directing", "job": "Director", "profile_path": "/people/dv.jpg"}
  ],
  "actors": "Ryan Gosling, Harrison Ford",
  "score_imdb": 8.0,
  "score_rotten_tomatoes": 88,
  "score_metacritic": 81,
  "score_tmdb": 7.6,
  "runtime": 164,
  "certification": "R",
  "poster_path": "/poster-42.jpg",
  "backdrop_path": "/backdrop-42.jpg",
  "logo_path": "https://assets.fanart.tv/fanart/movies/335984/logo.png",
  "clearart_path": "",
  "discart_path": "",
  "release_date": "2017-10-04",
  "total_versions": 2,
  "enrichment_status": "complete",
  "enrichment_version": 3,
  "last_enriched_at": "2024-05-01T12:00:00Z",
  "enrichment_sources": ["tmdb", "omdb", "fanart"],
  "versions": [` + versionJSON + `, {
    "id": 701,
    "movie_id": 42,
    "endpoint_id": "nas-2",
    "directory_path": "/media/movies/Blade Runner 2049 (2017)",
    "file_path": "/media/movies/Blade Runner 2049 (2017)/BR2049.1080p.mkv",
    "remote_url": "",
    "quality": "1080p",
    "quality_label": "HD",
    "quality_score": 60,
    "subtitle_languages": "en",
    "cover_path": "",
    "thumbnail_low_path": "",
    "thumbnail_high_path": "",
    "frame_paths": "",
    "video_codec": "h264",
    "video_profile": "High",
    "video_bitrate": 8000000,
    "video_framerate": 23.976,
    "video_resolution": "1920x1080",
    "video_hdr": "",
    "container_format": "matroska",
    "overall_bitrate": 8300000,
    "duration_seconds": 9834.5,
    "fingerprint": "",
    "processing_status": "pending",
    "analyzed_at": null
  }]
}`

// streamsEnvelopeJSON is the shape of HandleGetVersionStreams, ordered video first.
const streamsEnvelopeJSON = `{
  "streams": [
    {
      "index": 0,
      "stream_type": "video",
      "codec_name": "hevc",
      "codec_long_name": "H.265 / HEVC (High Efficiency Video Coding)",
      "profile": "Main 10",
      "level": "153",
      "width": 3840,
      "height": 2160,
      "bitrate": 51234567,
      "framerate": 23.976,
      "channels": 0,
      "channel_layout": "",
      "sample_rate": 0,
      "language": "",
      "title": "",
      "default_track": true,
      "forced_track": false,
      "hearing_impaired": false,
      "pix_fmt": "yuv420p10le",
      "color_space": "bt2020nc",
      "color_primaries": "bt2020",
      "color_transfer": "smpte2084",
      "hdr_type": "HDR10",
      "duration_seconds": 9834.5
    },
    {
      "index": 1,
      "stream_type": "audio",
      "codec_name": "truehd",
      "codec_long_name": "TrueHD Atmos",
      "profile": "",
      "level": "",
      "width": 0,
      "height": 0,
      "bitrate": 4200000,
      "framerate": 0,
      "channels": 8,
      "channel_layout": "7.1",
      "sample_rate": 48000,
      "language": "eng",
      "title": "Surround 7.1",
      "default_track": true,
      "forced_track": false,
      "hearing_impaired": false,
      "pix_fmt": "",
      "color_space": "",
      "color_primaries": "",
      "color_transfer": "",
      "hdr_type": "",
      "duration_seconds": 9834.5
    }
  ],
  "count": 2
}`

// providersEnvelopeJSON is HandleListMovies' provider sibling: one enabled metadata
// provider with a healthy report, one disabled provider that still reports its own health.
const providersEnvelopeJSON = `{
  "providers": [
    {
      "id": "tmdb",
      "name": "The Movie Database",
      "version": "1.2.0",
      "kind": "metadata",
      "capabilities": ["search", "details"],
      "enabled": true,
      "priority": 10,
      "source": "builtin",
      "health": {"state": "healthy", "reason": "", "retry_after": null}
    },
    {
      "id": "fanart",
      "name": "Fanart.tv",
      "version": "0.9.1",
      "kind": "artwork",
      "capabilities": ["artwork"],
      "enabled": false,
      "priority": 50,
      "source": "builtin",
      "health": {"state": "disabled", "reason": "provider is disabled; send PATCH /api/v1/providers/{id} with {\"enabled\":true} to re-enable it", "retry_after": "2024-05-01T13:00:00Z"}
    }
  ]
}`

// tmdbProviderJSON is the single-provider body of GET /api/v1/providers/tmdb and of a
// successful PATCH.
const tmdbProviderJSON = `{
  "id": "tmdb",
  "name": "The Movie Database",
  "version": "1.2.0",
  "kind": "metadata",
  "capabilities": ["search", "details"],
  "enabled": true,
  "priority": 5,
  "source": "builtin",
  "health": {"state": "healthy", "reason": "", "retry_after": null}
}`

// statsJSON is the CatalogStats body from HandleStats.
const statsJSON = `{
  "movie_count": 2,
  "version_count": 3,
  "complete_movies": 1,
  "incomplete_movies": 1,
  "complete_versions": 2,
  "incomplete_versions": 1,
  "missing_covers": 2,
  "missing_posters": 1,
  "api_keys_configured": 4
}`

// ---------------------------------------------------------------------------
// New
// ---------------------------------------------------------------------------

func TestNew_RejectsBaseURLWithoutSchemeOrHost(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
	}{
		{name: "empty", baseURL: ""},
		{name: "whitespace only", baseURL: "   "},
		{name: "no scheme", baseURL: "127.0.0.1:8080"},
		{name: "host only", baseURL: "catalog.example.com"},
		{name: "relative path", baseURL: "/api/v1"},
		{name: "scheme with no host", baseURL: "http://"},
		{name: "unparseable", baseURL: "://nope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := sdk.New(tc.baseURL)
			if err == nil {
				t.Fatalf("sdk.New(%q) returned a client (%+v), want an error", tc.baseURL, c)
			}
			if c != nil {
				t.Fatalf("sdk.New(%q) returned both a client and an error", tc.baseURL)
			}
			if !strings.Contains(err.Error(), "sdk:") {
				t.Fatalf("error %q is not prefixed with the package name", err)
			}
		})
	}
}

func TestNew_AcceptsNormalBaseURL(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		want    string
	}{
		{name: "loopback", baseURL: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{name: "https", baseURL: "https://catalog.example.com", want: "https://catalog.example.com"},
		{name: "surrounding whitespace", baseURL: "  http://127.0.0.1:8080  ", want: "http://127.0.0.1:8080"},
		{name: "trailing slash preserved on the base", baseURL: "http://127.0.0.1:8080/", want: "http://127.0.0.1:8080/"},
		{name: "path prefix", baseURL: "https://example.com/catalog", want: "https://example.com/catalog"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, tc.baseURL)
			if got := c.BaseURL(); got != tc.want {
				t.Fatalf("BaseURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNew_OptionsApplied(t *testing.T) {
	t.Run("user agent", func(t *testing.T) {
		srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, `{"status":"ok"}`)
		})
		c := newClient(t, srv.URL, sdk.WithUserAgent("my-consumer/9"))
		if _, err := c.Health(context.Background()); err != nil {
			t.Fatalf("Health: %v", err)
		}
		if got := rec.only(t).Header.Get("User-Agent"); got != "my-consumer/9" {
			t.Fatalf("User-Agent = %q, want %q", got, "my-consumer/9")
		}
	})

	t.Run("blank user agent keeps the default", func(t *testing.T) {
		srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, `{"status":"ok"}`)
		})
		c := newClient(t, srv.URL, sdk.WithUserAgent("   "))
		if _, err := c.Health(context.Background()); err != nil {
			t.Fatalf("Health: %v", err)
		}
		if got := rec.only(t).Header.Get("User-Agent"); got != "llm-catalog-sdk/1" {
			t.Fatalf("User-Agent = %q, want the default llm-catalog-sdk/1", got)
		}
	})

	t.Run("custom http client is used", func(t *testing.T) {
		srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, `{"status":"ok"}`)
		})
		var used bool
		hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			used = true
			return http.DefaultTransport.RoundTrip(r)
		})}
		c := newClient(t, srv.URL, sdk.WithHTTPClient(hc))
		if _, err := c.Health(context.Background()); err != nil {
			t.Fatalf("Health: %v", err)
		}
		if !used {
			t.Fatal("WithHTTPClient was ignored: the supplied transport never ran")
		}
		if rec.count() != 1 {
			t.Fatalf("server received %d requests, want 1", rec.count())
		}
	})

	t.Run("nil http client keeps the default", func(t *testing.T) {
		srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, `{"status":"ok"}`)
		})
		c := newClient(t, srv.URL, sdk.WithHTTPClient(nil))
		if _, err := c.Health(context.Background()); err != nil {
			t.Fatalf("Health with nil option: %v", err)
		}
	})
}

// roundTripFunc adapts a function into an http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// ---------------------------------------------------------------------------
// Health
// ---------------------------------------------------------------------------

func TestHealth_DecodesStatus(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"status":"ok"}`)
	})

	c := newClient(t, srv.URL)
	health, err := c.Health(context.Background())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health == nil {
		t.Fatal("Health returned a nil body with no error")
	}
	if health.Status != "ok" {
		t.Fatalf("Status = %q, want %q", health.Status, "ok")
	}

	got := rec.only(t)
	if got.Method != http.MethodGet {
		t.Fatalf("method = %s, want GET", got.Method)
	}
	if got.Path != "/health" {
		t.Fatalf("path = %q, want %q", got.Path, "/health")
	}
	if accept := got.Header.Get("Accept"); accept != "application/json" {
		t.Fatalf("Accept = %q, want application/json", accept)
	}
	// A GET carries no body, so it must not claim a content type for one.
	if ct := got.Header.Get("Content-Type"); ct != "" {
		t.Fatalf("Content-Type = %q on a bodyless GET, want it absent", ct)
	}
	if len(got.Body) != 0 {
		t.Fatalf("GET body = %q, want empty", got.Body)
	}
}

// ---------------------------------------------------------------------------
// Movies
// ---------------------------------------------------------------------------

func TestMoviesList_SendsPagingAndDecodesEnvelope(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/movies" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, moviesEnvelopeJSON)
	})

	c := newClient(t, srv.URL)
	list, err := c.Movies().List(context.Background(), sdk.ListOptions{Limit: 2, Offset: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet {
		t.Fatalf("method = %s, want GET", got.Method)
	}
	if got.Path != "/api/v1/movies" {
		t.Fatalf("path = %q, want /api/v1/movies", got.Path)
	}
	if got.Query.Get("limit") != "2" {
		t.Fatalf("limit query = %q, want 2 (raw query %q)", got.Query.Get("limit"), got.RawQuery)
	}
	if got.Query.Get("offset") != "10" {
		t.Fatalf("offset query = %q, want 10 (raw query %q)", got.Query.Get("offset"), got.RawQuery)
	}

	if list.Count != 2 || list.Limit != 2 || list.Offset != 10 {
		t.Fatalf("envelope = count %d limit %d offset %d, want 2/2/10", list.Count, list.Limit, list.Offset)
	}
	if len(list.Movies) != 2 {
		t.Fatalf("got %d movies, want 2", len(list.Movies))
	}
	first := list.Movies[0]
	if first.ID != 42 || first.CanonicalTitle != "Blade Runner 2049" || first.Year != 2017 {
		t.Fatalf("first movie = %+v, want id 42 / Blade Runner 2049 / 2017", first)
	}
	if first.TMDBID != 335984 || first.IMDBID != "tt1856101" {
		t.Fatalf("first movie external ids = tmdb %d imdb %q", first.TMDBID, first.IMDBID)
	}
	if first.ScoreIMDB != 8.0 || first.ScoreRottenTomatoes != 88 || first.ScoreMetacritic != 81 {
		t.Fatalf("first movie scores = %v/%d/%d, want 8/88/81",
			first.ScoreIMDB, first.ScoreRottenTomatoes, first.ScoreMetacritic)
	}
	if first.TotalVersions != 2 || first.EnrichmentStatus != "complete" {
		t.Fatalf("first movie versions/status = %d/%q, want 2/complete",
			first.TotalVersions, first.EnrichmentStatus)
	}
	second := list.Movies[1]
	if second.ID != 43 || second.PosterPath != "" || second.EnrichmentStatus != "pending" {
		t.Fatalf("second movie = %+v, want id 43 with empty poster and pending status", second)
	}
}

func TestMoviesList_ZeroOptionsSendsNoPagingParameters(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, moviesEnvelopeJSON)
	})

	c := newClient(t, srv.URL)
	if _, err := c.Movies().List(context.Background(), sdk.ListOptions{}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if raw := rec.only(t).RawQuery; raw != "" {
		t.Fatalf("raw query = %q, want empty: the server applies its own defaults", raw)
	}
}

// TestMoviesList_NullMoviesDecodeAsEmpty covers gin's encoding of a nil slice: the real
// handler emits "movies": null for an empty result set, which must not be an error.
func TestMoviesList_NullMoviesDecodeAsEmpty(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, nullMoviesEnvelopeJSON)
	})

	c := newClient(t, srv.URL)
	list, err := c.Movies().List(context.Background(), sdk.ListOptions{})
	if err != nil {
		t.Fatalf("List with a null movies array: %v", err)
	}
	if list == nil {
		t.Fatal("List returned nil with no error")
	}
	if len(list.Movies) != 0 {
		t.Fatalf("got %d movies, want 0", len(list.Movies))
	}
	if list.Count != 0 || list.Limit != 50 {
		t.Fatalf("envelope = count %d limit %d, want 0/50", list.Count, list.Limit)
	}
}

func TestMoviesList_BaseURLWithTrailingSlashDoesNotDoubleSlash(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, moviesEnvelopeJSON)
	})

	c := newClient(t, srv.URL+"/")
	if _, err := c.Movies().List(context.Background(), sdk.ListOptions{}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if got := rec.only(t).Path; got != "/api/v1/movies" {
		t.Fatalf("path = %q, want /api/v1/movies", got)
	}
}

// TestMoviesList_BaseURLPathPrefixIsPreserved documents that a base URL carrying a path
// prefix (a service mounted behind /catalog) prefixes every request.
func TestMoviesList_BaseURLPathPrefixIsPreserved(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, moviesEnvelopeJSON)
	})

	c := newClient(t, srv.URL+"/catalog/")
	if _, err := c.Movies().List(context.Background(), sdk.ListOptions{}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if got := rec.only(t).Path; got != "/catalog/api/v1/movies" {
		t.Fatalf("path = %q, want /catalog/api/v1/movies", got)
	}
}

func TestMoviesGet_DecodesDetailWithNestedVersions(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/movies/42" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, movieDetailJSON)
	})

	c := newClient(t, srv.URL)
	movie, err := c.Movies().Get(context.Background(), 42)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/movies/42" {
		t.Fatalf("request = %s %s, want GET /api/v1/movies/42", got.Method, got.Path)
	}

	if movie.ID != 42 || movie.CanonicalTitle != "Blade Runner 2049" {
		t.Fatalf("movie = id %d title %q", movie.ID, movie.CanonicalTitle)
	}
	if movie.OriginalTitle != "Blade Runner 2049" || movie.Tagline != "There is an order to things." {
		t.Fatalf("movie original title/tagline = %q/%q", movie.OriginalTitle, movie.Tagline)
	}
	if movie.Language != "en" || movie.Runtime != 164 || movie.Certification != "R" {
		t.Fatalf("movie language/runtime/cert = %q/%d/%q", movie.Language, movie.Runtime, movie.Certification)
	}
	if len(movie.OriginCountry) != 3 || movie.OriginCountry[0] != "US" {
		t.Fatalf("origin_country = %v, want [US GB CA]", movie.OriginCountry)
	}
	if len(movie.Genres) != 2 || movie.Genres[1] != "Drama" {
		t.Fatalf("genres = %v, want [Science Fiction Drama]", movie.Genres)
	}
	if len(movie.Keywords) != 3 {
		t.Fatalf("keywords = %v, want 3 entries", movie.Keywords)
	}
	if len(movie.Cast) != 2 || movie.Cast[0].Name != "Ryan Gosling" ||
		movie.Cast[0].Character != "K" || movie.Cast[1].Order != 1 {
		t.Fatalf("cast = %+v", movie.Cast)
	}
	if len(movie.Crew) != 1 || movie.Crew[0].Job != "Director" || movie.Crew[0].Department != "Directing" {
		t.Fatalf("crew = %+v", movie.Crew)
	}
	if movie.ScoreTMDb != 7.6 || movie.ScoreIMDB != 8.0 {
		t.Fatalf("scores = tmdb %v imdb %v, want 7.6/8", movie.ScoreTMDb, movie.ScoreIMDB)
	}
	if movie.LogoPath != "https://assets.fanart.tv/fanart/movies/335984/logo.png" {
		t.Fatalf("logo_path = %q, want the remote Fanart.tv URL verbatim", movie.LogoPath)
	}
	if movie.EnrichmentVersion != 3 || movie.LastEnrichedAt != "2024-05-01T12:00:00Z" {
		t.Fatalf("enrichment version/at = %d/%q", movie.EnrichmentVersion, movie.LastEnrichedAt)
	}
	if len(movie.EnrichmentSources) != 3 || movie.EnrichmentSources[2] != "fanart" {
		t.Fatalf("enrichment_sources = %v", movie.EnrichmentSources)
	}

	if len(movie.Versions) != 2 {
		t.Fatalf("got %d versions, want 2 (nested versions must decode)", len(movie.Versions))
	}
	v := movie.Versions[0]
	if v.ID != 700 || v.MovieID != 42 || v.Quality != "2160p" || v.QualityScore != 95 {
		t.Fatalf("version[0] = %+v", v)
	}
	if v.VideoBitrate != 51234567 || v.VideoFramerate != 23.976 || v.OverallBitrate != 54000000 {
		t.Fatalf("version[0] bitrates/framerate = %d/%v/%d",
			v.VideoBitrate, v.VideoFramerate, v.OverallBitrate)
	}
	if v.DurationSeconds != 9834.5 || v.VideoHDR != "HDR10" || v.ContainerFormat != "matroska" {
		t.Fatalf("version[0] duration/hdr/container = %v/%q/%q",
			v.DurationSeconds, v.VideoHDR, v.ContainerFormat)
	}
	if v.AnalyzedAt == nil || *v.AnalyzedAt != "2024-05-01T12:00:00Z" {
		t.Fatalf("version[0] analyzed_at = %v, want the timestamp", v.AnalyzedAt)
	}

	pending := movie.Versions[1]
	if pending.ID != 701 || pending.ProcessingStatus != "pending" {
		t.Fatalf("version[1] = %+v", pending)
	}
	if pending.AnalyzedAt != nil {
		t.Fatalf("version[1] analyzed_at = %q, want nil for a JSON null", *pending.AnalyzedAt)
	}
}

func TestMoviesGet_NotFoundIsTyped(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"error":"movie not found"}`)
	})

	c := newClient(t, srv.URL)
	movie, err := c.Movies().Get(context.Background(), 999)
	if err == nil {
		t.Fatalf("Get on a 404 returned %+v and no error", movie)
	}
	if movie != nil {
		t.Fatalf("Get on a 404 returned a non-nil movie: %+v", movie)
	}
	if !sdk.IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}

	apiErr := asAPIError(t, err)
	if apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("StatusCode = %d, want 404", apiErr.StatusCode)
	}
	if apiErr.Message != "movie not found" {
		t.Fatalf("Message = %q, want the server's own message %q", apiErr.Message, "movie not found")
	}
	if apiErr.Method != http.MethodGet {
		t.Fatalf("Method = %q, want GET", apiErr.Method)
	}
	if apiErr.Path != "/api/v1/movies/999" {
		t.Fatalf("Path = %q, want /api/v1/movies/999", apiErr.Path)
	}
	if rec.count() != 1 {
		t.Fatalf("server received %d requests, want 1", rec.count())
	}
	// The message must appear in the rendered error, or a log line loses the cause.
	if !strings.Contains(err.Error(), "movie not found") ||
		!strings.Contains(err.Error(), "404") ||
		!strings.Contains(err.Error(), "/api/v1/movies/999") {
		t.Fatalf("Error() = %q, want method, path, status and message", err.Error())
	}
}

func TestMoviesGet_ServerErrorIsNotNotFound(t *testing.T) {
	// The real handler answers a fault with a generic message on purpose.
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusInternalServerError, `{"error":"internal server error"}`)
	})

	c := newClient(t, srv.URL)
	_, err := c.Movies().Get(context.Background(), 42)
	if err == nil {
		t.Fatal("Get on a 500 returned no error")
	}
	if sdk.IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = true for a 500, want false", err)
	}
	apiErr := asAPIError(t, err)
	if apiErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("StatusCode = %d, want 500", apiErr.StatusCode)
	}
	if apiErr.Message != "internal server error" {
		t.Fatalf("Message = %q, want %q", apiErr.Message, "internal server error")
	}
}

func TestAPIError_NonJSONBodyBecomesMessage(t *testing.T) {
	// A proxy or a plain http.Error replies with text, not JSON. The SDK must still
	// surface something a human can read instead of an empty message.
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "upstream node down\n")
	})

	c := newClient(t, srv.URL)
	_, err := c.Health(context.Background())
	apiErr := asAPIError(t, err)
	if apiErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("StatusCode = %d, want 502", apiErr.StatusCode)
	}
	if apiErr.Message != "upstream node down" {
		t.Fatalf("Message = %q, want the trimmed body", apiErr.Message)
	}
}

func TestIsNotFound_RejectsNonAPIErrors(t *testing.T) {
	if sdk.IsNotFound(nil) {
		t.Fatal("IsNotFound(nil) = true, want false")
	}
	if sdk.IsNotFound(errors.New("boom")) {
		t.Fatal("IsNotFound(plain error) = true, want false")
	}
	wrapped := &wrappedError{err: &sdk.APIError{StatusCode: http.StatusNotFound, Method: "GET", Path: "/x"}}
	if !sdk.IsNotFound(wrapped) {
		t.Fatal("IsNotFound(wrapped 404) = false, want true: errors.As must unwrap")
	}
}

type wrappedError struct{ err error }

func (w *wrappedError) Error() string { return "wrapped: " + w.err.Error() }
func (w *wrappedError) Unwrap() error { return w.err }

func TestMoviesVersions(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/movies/42/versions" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"versions":[`+versionJSON+`],"count":1}`)
	})

	c := newClient(t, srv.URL)
	list, err := c.Movies().Versions(context.Background(), 42)
	if err != nil {
		t.Fatalf("Versions: %v", err)
	}
	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/movies/42/versions" {
		t.Fatalf("request = %s %s, want GET /api/v1/movies/42/versions", got.Method, got.Path)
	}
	if list.Count != 1 || len(list.Versions) != 1 {
		t.Fatalf("envelope = count %d len %d, want 1/1", list.Count, len(list.Versions))
	}
	v := list.Versions[0]
	if v.ID != 700 || v.EndpointID != "nas-1" || v.QualityLabel != "4K HDR" {
		t.Fatalf("version = %+v", v)
	}
	if v.SubtitleLanguages != "en,fr,de" || v.FramePaths == "" || v.Fingerprint != "sha256:abc123" {
		t.Fatalf("version string fields = %+v", v)
	}
}

func TestMoviesReprocess_Posts(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/movies/42/reprocess" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected request"}`)
			return
		}
		writeJSON(w, http.StatusOK, `{
			"movie_id": 42,
			"status": "reprocessing_queued",
			"versions_reset": 2,
			"message": "Movie queued for re-processing. Run catalog-scan scan to process."
		}`)
	})

	c := newClient(t, srv.URL)
	if err := c.Movies().Reprocess(context.Background(), 42); err != nil {
		t.Fatalf("Reprocess: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodPost {
		t.Fatalf("method = %s, want POST (reprocess is a mutation)", got.Method)
	}
	if got.Path != "/api/v1/movies/42/reprocess" {
		t.Fatalf("path = %q, want /api/v1/movies/42/reprocess", got.Path)
	}
	// No request body: the id is in the path, so a phantom body would be noise.
	if len(got.Body) != 0 {
		t.Fatalf("body = %q, want empty", got.Body)
	}
	if ct := got.Header.Get("Content-Type"); ct != "" {
		t.Fatalf("Content-Type = %q, want it absent when there is no body", ct)
	}
}

func TestMoviesReprocess_UnknownMovieIsNotFound(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"error":"movie not found"}`)
	})

	c := newClient(t, srv.URL)
	err := c.Movies().Reprocess(context.Background(), 999)
	if err == nil {
		t.Fatal("Reprocess on a 404 returned no error")
	}
	if !sdk.IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}
	if msg := asAPIError(t, err).Message; msg != "movie not found" {
		t.Fatalf("Message = %q, want %q", msg, "movie not found")
	}
}

func TestMoviesSearch_EmptyQuerySendsNothing(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{name: "empty", query: ""},
		{name: "spaces", query: "   "},
		{name: "tab and newline", query: "\t\n "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				// Reaching this handler at all is the failure.
				writeJSON(w, http.StatusOK, searchEnvelopeJSON)
			})

			c := newClient(t, srv.URL)
			list, err := c.Movies().Search(context.Background(), tc.query, 10)
			if err == nil {
				t.Fatalf("Search(%q) returned %+v and no error", tc.query, list)
			}
			if list != nil {
				t.Fatalf("Search(%q) returned a non-nil list with an error", tc.query)
			}
			if rec.count() != 0 {
				t.Fatalf("server received %d requests for a rejected query, want 0", rec.count())
			}
		})
	}
}

func TestMoviesSearch_SendsQueryAndDecodesEnvelope(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/search" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, searchEnvelopeJSON)
	})

	c := newClient(t, srv.URL)
	list, err := c.Movies().Search(context.Background(), "  Runner  ", 1)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/search" {
		t.Fatalf("request = %s %s, want GET /api/v1/search", got.Method, got.Path)
	}
	if q := got.Query.Get("q"); q != "Runner" {
		t.Fatalf("q = %q, want the trimmed query Runner", q)
	}
	if limit := got.Query.Get("limit"); limit != "1" {
		t.Fatalf("limit = %q, want 1", limit)
	}

	if list.Query != "Runner" || list.Count != 1 || len(list.Movies) != 1 {
		t.Fatalf("envelope = query %q count %d len %d, want Runner/1/1",
			list.Query, list.Count, len(list.Movies))
	}
	if list.Movies[0].CanonicalTitle != "Blade Runner 2049" {
		t.Fatalf("first hit = %q", list.Movies[0].CanonicalTitle)
	}
}

func TestMoviesStats(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/stats" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, statsJSON)
	})

	c := newClient(t, srv.URL)
	stats, err := c.Movies().Stats(context.Background())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/stats" {
		t.Fatalf("request = %s %s, want GET /api/v1/stats", got.Method, got.Path)
	}

	want := sdk.CatalogStats{
		MovieCount:         2,
		VersionCount:       3,
		CompleteMovies:     1,
		IncompleteMovies:   1,
		CompleteVersions:   2,
		IncompleteVersions: 1,
		MissingCovers:      2,
		MissingPosters:     1,
		APIKeysConfigured:  4,
	}
	if *stats != want {
		t.Fatalf("stats mismatch:\n got: %+v\nwant: %+v", *stats, want)
	}
}

// ---------------------------------------------------------------------------
// Versions
// ---------------------------------------------------------------------------

func TestVersionsGet(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/versions/700" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, versionJSON)
	})

	c := newClient(t, srv.URL)
	v, err := c.Versions().Get(context.Background(), 700)
	if err != nil {
		t.Fatalf("Versions().Get: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/versions/700" {
		t.Fatalf("request = %s %s, want GET /api/v1/versions/700", got.Method, got.Path)
	}
	if v.ID != 700 || v.MovieID != 42 {
		t.Fatalf("version = id %d movie %d, want 700/42", v.ID, v.MovieID)
	}
	if v.FilePath != "/media/movies/Blade Runner 2049 (2017)/BR2049.2160p.mkv" {
		t.Fatalf("file_path = %q", v.FilePath)
	}
	if v.RemoteURL != "smb://nas-1/movies/BR2049.2160p.mkv" {
		t.Fatalf("remote_url = %q", v.RemoteURL)
	}
	if v.VideoResolution != "3840x2160" || v.VideoCodec != "hevc" || v.VideoProfile != "Main 10" {
		t.Fatalf("video fields = %+v", v)
	}
}

func TestVersionsGet_NotFound(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"error":"version not found"}`)
	})

	c := newClient(t, srv.URL)
	v, err := c.Versions().Get(context.Background(), 999)
	if err == nil {
		t.Fatalf("Get on a 404 returned %+v and no error", v)
	}
	if !sdk.IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}
	if msg := asAPIError(t, err).Message; msg != "version not found" {
		t.Fatalf("Message = %q, want %q", msg, "version not found")
	}
}

func TestVersionsStreams(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/versions/700/streams" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, streamsEnvelopeJSON)
	})

	c := newClient(t, srv.URL)
	list, err := c.Versions().Streams(context.Background(), 700)
	if err != nil {
		t.Fatalf("Streams: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/versions/700/streams" {
		t.Fatalf("request = %s %s, want GET /api/v1/versions/700/streams", got.Method, got.Path)
	}

	if list.Count != 2 || len(list.Streams) != 2 {
		t.Fatalf("envelope = count %d len %d, want 2/2", list.Count, len(list.Streams))
	}
	video := list.Streams[0]
	if video.StreamType != "video" || video.CodecName != "hevc" || video.Width != 3840 || video.Height != 2160 {
		t.Fatalf("video stream = %+v", video)
	}
	if video.HDRType != "HDR10" || video.ColorTransfer != "smpte2084" || video.PixFmt != "yuv420p10le" {
		t.Fatalf("video HDR fields = %+v", video)
	}
	if !video.DefaultTrack || video.ForcedTrack || video.HearingImpaired {
		t.Fatalf("video track flags = default %v forced %v hi %v, want true/false/false",
			video.DefaultTrack, video.ForcedTrack, video.HearingImpaired)
	}
	audio := list.Streams[1]
	if audio.StreamType != "audio" || audio.Channels != 8 || audio.ChannelLayout != "7.1" {
		t.Fatalf("audio stream = %+v", audio)
	}
	if audio.SampleRate != 48000 || audio.Language != "eng" || audio.Title != "Surround 7.1" {
		t.Fatalf("audio language fields = %+v", audio)
	}
	if audio.DurationSeconds != 9834.5 {
		t.Fatalf("audio duration = %v, want 9834.5", audio.DurationSeconds)
	}
}

// ---------------------------------------------------------------------------
// Providers
// ---------------------------------------------------------------------------

func TestProvidersList(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/providers" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, providersEnvelopeJSON)
	})

	c := newClient(t, srv.URL)
	list, err := c.Providers().List(context.Background())
	if err != nil {
		t.Fatalf("Providers().List: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/providers" {
		t.Fatalf("request = %s %s, want GET /api/v1/providers", got.Method, got.Path)
	}

	if len(list.Providers) != 2 {
		t.Fatalf("got %d providers, want 2 (disabled ones must be listed too)", len(list.Providers))
	}
	tmdb := list.Providers[0]
	if tmdb.ID != "tmdb" || tmdb.Name != "The Movie Database" || tmdb.Kind != "metadata" {
		t.Fatalf("provider[0] = %+v", tmdb)
	}
	if !tmdb.Enabled || tmdb.Priority != 10 || tmdb.Source != "builtin" || tmdb.Version != "1.2.0" {
		t.Fatalf("provider[0] flags = %+v", tmdb)
	}
	if len(tmdb.Capabilities) != 2 || tmdb.Capabilities[0] != "search" || tmdb.Capabilities[1] != "details" {
		t.Fatalf("provider[0] capabilities = %v, want [search details] in order", tmdb.Capabilities)
	}
	if tmdb.Health.State != "healthy" || tmdb.Health.Reason != "" || tmdb.Health.RetryAfter != nil {
		t.Fatalf("provider[0] health = %+v, want healthy with no reason and no retry_after", tmdb.Health)
	}

	fanart := list.Providers[1]
	if fanart.Enabled {
		t.Fatal("provider[1] enabled = true, want false")
	}
	if fanart.Health.State != "disabled" || fanart.Health.Reason == "" {
		t.Fatalf("provider[1] health = %+v, want state disabled with a reason", fanart.Health)
	}
	if fanart.Health.RetryAfter == nil || *fanart.Health.RetryAfter != "2024-05-01T13:00:00Z" {
		t.Fatalf("provider[1] retry_after = %v, want the timestamp", fanart.Health.RetryAfter)
	}
}

func TestProvidersGet(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/providers/tmdb" {
			writeJSON(w, http.StatusNotFound, `{"error":"unexpected path"}`)
			return
		}
		writeJSON(w, http.StatusOK, tmdbProviderJSON)
	})

	c := newClient(t, srv.URL)
	p, err := c.Providers().Get(context.Background(), "tmdb")
	if err != nil {
		t.Fatalf("Providers().Get: %v", err)
	}

	got := rec.only(t)
	if got.Method != http.MethodGet || got.Path != "/api/v1/providers/tmdb" {
		t.Fatalf("request = %s %s, want GET /api/v1/providers/tmdb", got.Method, got.Path)
	}
	if p.ID != "tmdb" || p.Priority != 5 || !p.Enabled {
		t.Fatalf("provider = %+v, want tmdb/priority 5/enabled", p)
	}
	if p.Health.State != "healthy" {
		t.Fatalf("health = %+v, want healthy", p.Health)
	}
}

// TestProvidersGet_EscapedIDIsDoubleEscaped records a real defect in the SDK.
//
// Providers().Get/Update build the path as "/api/v1/providers/" + url.PathEscape(id) and
// then assign it to url.URL.Path. url.URL.Path is unescaped by contract, so the already
// escaped id is escaped a second time: id "a b" goes out as /api/v1/providers/a%2520b and
// the server decodes the id "a%20b", which it will never find. Plain ids (tmdb, omdb,
// fanart) contain nothing to escape, so today it is latent rather than visible.
//
// The behaviour is pinned, not fixed, because changing what an existing public method
// puts on the wire is the owner's call, not the test suite's.
func TestProvidersGet_EscapedIDIsDoubleEscaped(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"error":"provider not found"}`)
	})

	c := newClient(t, srv.URL)

	t.Run("plain id is sent verbatim", func(t *testing.T) {
		if _, err := c.Providers().Get(context.Background(), "tmdb"); err == nil {
			t.Fatal("Get on a 404 returned no error")
		}
		if got := rec.all()[0].RequestURI; got != "/api/v1/providers/tmdb" {
			t.Fatalf("request URI = %q, want /api/v1/providers/tmdb", got)
		}
	})

	t.Run("escapable id is escaped twice", func(t *testing.T) {
		if _, err := c.Providers().Get(context.Background(), "a b"); err == nil {
			t.Fatal("Get on a 404 returned no error")
		}
		got := rec.all()[1]
		if got.RequestURI != "/api/v1/providers/a%2520b" {
			t.Fatalf("request URI = %q, want /api/v1/providers/a%%2520b (double-escaped)", got.RequestURI)
		}
		// The space survives into the path the handler will look up, so the id it
		// searches for is "a%20b", not the "a b" the caller passed.
		if got.Path != "/api/v1/providers/a%20b" {
			t.Fatalf("server-side path = %q, want /api/v1/providers/a%%20b - the id the handler "+
				"resolves is not the id the caller supplied", got.Path)
		}
	})
}

func TestProvidersGet_NotFound(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"error":"provider not found"}`)
	})

	c := newClient(t, srv.URL)
	p, err := c.Providers().Get(context.Background(), "nope")
	if err == nil {
		t.Fatalf("Get on an unknown provider returned %+v and no error", p)
	}
	if !sdk.IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}
	if msg := asAPIError(t, err).Message; msg != "provider not found" {
		t.Fatalf("Message = %q, want %q", msg, "provider not found")
	}
}

func TestProvidersUpdate_SendsExactlyTheSetFields(t *testing.T) {
	enabledTrue := true
	enabledFalse := false
	priority := 5
	priorityZero := 0

	cases := []struct {
		name string
		send sdk.ProviderUpdate
		want string
	}{
		{name: "enabled true only", send: sdk.ProviderUpdate{Enabled: &enabledTrue}, want: `{"enabled":true}`},
		{name: "enabled false only", send: sdk.ProviderUpdate{Enabled: &enabledFalse}, want: `{"enabled":false}`},
		{name: "priority only", send: sdk.ProviderUpdate{Priority: &priority}, want: `{"priority":5}`},
		{name: "priority zero is sent, not omitted", send: sdk.ProviderUpdate{Priority: &priorityZero}, want: `{"priority":0}`},
		{name: "both", send: sdk.ProviderUpdate{Enabled: &enabledTrue, Priority: &priority}, want: `{"enabled":true,"priority":5}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch || r.URL.Path != "/api/v1/providers/tmdb" {
					writeJSON(w, http.StatusNotFound, `{"error":"unexpected request"}`)
					return
				}
				writeJSON(w, http.StatusOK, tmdbProviderJSON)
			})

			c := newClient(t, srv.URL)
			p, err := c.Providers().Update(context.Background(), "tmdb", tc.send)
			if err != nil {
				t.Fatalf("Update: %v", err)
			}
			if p == nil || p.ID != "tmdb" {
				t.Fatalf("Update returned %+v, want the provider the server re-read", p)
			}

			got := rec.only(t)
			if got.Method != http.MethodPatch {
				t.Fatalf("method = %s, want PATCH", got.Method)
			}
			if got.Path != "/api/v1/providers/tmdb" {
				t.Fatalf("path = %q, want /api/v1/providers/tmdb", got.Path)
			}
			if string(got.Body) != tc.want {
				t.Fatalf("body = %s, want exactly %s (nil fields must be omitted)", got.Body, tc.want)
			}
			if ct := got.Header.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", ct)
			}
			// The patch must be a strictly smaller-than-the-struct object: an omitted
			// field is "leave unchanged", so an invented value would reset it.
			if strings.Contains(string(got.Body), "null") {
				t.Fatalf("body = %s contains null, want omitted fields", got.Body)
			}
		})
	}
}

func TestProvidersUpdate_NoFieldsSendsNothing(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		// The real handler answers this with 400; the SDK must not even ask.
		writeJSON(w, http.StatusBadRequest, `{"error":"request body must set enabled and/or priority"}`)
	})

	c := newClient(t, srv.URL)
	p, err := c.Providers().Update(context.Background(), "tmdb", sdk.ProviderUpdate{})
	if err == nil {
		t.Fatalf("Update with an empty body returned %+v and no error", p)
	}
	if p != nil {
		t.Fatalf("Update with an empty body returned a non-nil provider: %+v", p)
	}
	if rec.count() != 0 {
		t.Fatalf("server received %d requests for an empty update, want 0", rec.count())
	}
}

func TestProvidersUpdate_NotFound(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"error":"provider not found"}`)
	})

	enabled := true
	c := newClient(t, srv.URL)
	_, err := c.Providers().Update(context.Background(), "nope", sdk.ProviderUpdate{Enabled: &enabled})
	if err == nil {
		t.Fatal("Update on an unknown provider returned no error")
	}
	if !sdk.IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}
}

// ---------------------------------------------------------------------------
// Assets - URL construction
// ---------------------------------------------------------------------------

func TestAssetsCoverURL(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		movieID int64
		want    string
	}{
		{name: "plain base", baseURL: "http://127.0.0.1:8080", movieID: 42, want: "http://127.0.0.1:8080/covers/42"},
		{name: "trailing slash base", baseURL: "http://127.0.0.1:8080/", movieID: 42, want: "http://127.0.0.1:8080/covers/42"},
		{name: "path prefix with slash", baseURL: "https://example.com/catalog/", movieID: 7, want: "https://example.com/catalog/covers/7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, tc.baseURL)
			if got := c.Assets().CoverURL(tc.movieID); got != tc.want {
				t.Fatalf("CoverURL(%d) = %q, want %q", tc.movieID, got, tc.want)
			}
		})
	}
}

func TestAssetsArtworkURL(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		movieID int64
		artType string
		want    string
	}{
		{name: "logo", baseURL: "http://127.0.0.1:8080", movieID: 42, artType: "logo",
			want: "http://127.0.0.1:8080/artwork/42/logo"},
		{name: "clearart with trailing slash base", baseURL: "http://127.0.0.1:8080/", movieID: 42, artType: "clearart",
			want: "http://127.0.0.1:8080/artwork/42/clearart"},
		{name: "discart with path prefix", baseURL: "https://example.com/catalog/", movieID: 7, artType: "discart",
			want: "https://example.com/catalog/artwork/7/discart"},
		{name: "art type is escaped", baseURL: "http://127.0.0.1:8080", movieID: 7, artType: "a/b",
			want: "http://127.0.0.1:8080/artwork/7/a%2Fb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, tc.baseURL)
			if got := c.Assets().ArtworkURL(tc.movieID, tc.artType); got != tc.want {
				t.Fatalf("ArtworkURL(%d, %q) = %q, want %q", tc.movieID, tc.artType, got, tc.want)
			}
		})
	}
}

// TestAssetsLinks_MatchServerRoutes checks the URLs the SDK builds against the routes the
// service actually registers: GET /api/v1/covers/{movie_id} and
// GET /api/v1/artwork/{movie_id}/{type} (see cmd/api-gin/main.go).
//
// Both asset URLs are built WITHOUT the /api/v1 prefix that every other SDK path carries,
// so against a server exposing the documented routes they are a 404. This test pins that
// behaviour and would go red the moment the URLs are corrected - which is the point: the
// mismatch is recorded in a test instead of a comment nobody reads. The control case in
// each subtest proves the fixture really does serve the asset at the documented route, so
// a failure cannot be blamed on the test server.
func TestAssetsLinks_MatchServerRoutes(t *testing.T) {
	const pngBody = "\x89PNG\r\n\x1a\n-fake-image-bytes"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/covers/{movie_id}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, pngBody)
	})
	mux.HandleFunc("GET /api/v1/artwork/{movie_id}/{type}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, pngBody)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"error":"404 page not found"}`)
	})

	srv, rec := newServer(t, mux.ServeHTTP)
	c := newClient(t, srv.URL)

	t.Run("cover", func(t *testing.T) {
		// Control: the fixture serves the asset at the documented route.
		if body, ct, err := c.Assets().Fetch(context.Background(), srv.URL+"/api/v1/covers/42"); err != nil {
			t.Fatalf("control fetch of the documented route: %v", err)
		} else if string(body) != pngBody || ct != "image/png" {
			t.Fatalf("control fetch = %q (%q), want the served PNG", body, ct)
		}

		// The URL CoverURL builds lacks /api/v1, so it misses the route.
		body, ct, err := c.Assets().Fetch(context.Background(), c.Assets().CoverURL(42))
		if err == nil {
			t.Fatalf("Fetch(%s) succeeded with %q (%q); CoverURL currently omits the /api/v1 prefix",
				c.Assets().CoverURL(42), body, ct)
		}
		if !sdk.IsNotFound(err) {
			t.Fatalf("IsNotFound(%v) = false, want true for the unregistered path", err)
		}
	})

	t.Run("artwork", func(t *testing.T) {
		if _, _, err := c.Assets().Fetch(context.Background(), srv.URL+"/api/v1/artwork/42/logo"); err != nil {
			t.Fatalf("control fetch of the documented route: %v", err)
		}
		if _, _, err := c.Assets().Fetch(context.Background(), c.Assets().ArtworkURL(42, "logo")); err == nil {
			t.Fatalf("Fetch(%s) succeeded; ArtworkURL currently omits the /api/v1 prefix",
				c.Assets().ArtworkURL(42, "logo"))
		}
	})

	// Record the paths the asset fetches used, so the omission is visible in a failure log.
	var paths []string
	for _, r := range rec.all() {
		paths = append(paths, r.Path)
	}
	want := []string{"/api/v1/covers/42", "/covers/42", "/api/v1/artwork/42/logo", "/artwork/42/logo"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}

// ---------------------------------------------------------------------------
// Assets - Fetch
// ---------------------------------------------------------------------------

func TestAssetsFetch_ReturnsBytesAndContentType(t *testing.T) {
	const png = "\x89PNG\r\n\x1a\n0123456789"
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, png)
	})

	c := newClient(t, srv.URL)
	target := srv.URL + "/api/v1/covers/42"
	body, contentType, err := c.Assets().Fetch(context.Background(), target)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if string(body) != png {
		t.Fatalf("body = %q, want the served bytes", body)
	}
	if contentType != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", contentType)
	}
	if got := rec.only(t).Path; got != "/api/v1/covers/42" {
		t.Fatalf("path = %q, want /api/v1/covers/42", got)
	}
}

func TestAssetsFetch_Non2xxBecomesAPIError(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantMsg    string
		checkIsNot bool
	}{
		{
			name:    "404 with json envelope",
			status:  http.StatusNotFound,
			body:    `{"error":"no cover for this movie"}`,
			wantMsg: "no cover for this movie",
		},
		{
			name:    "500 with json envelope",
			status:  http.StatusInternalServerError,
			body:    `{"error":"internal server error"}`,
			wantMsg: "internal server error",
		},
		{
			name:    "403 with plain text",
			status:  http.StatusForbidden,
			body:    "forbidden\n",
			wantMsg: "forbidden",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, tc.status, tc.body)
			})

			c := newClient(t, srv.URL)
			target := srv.URL + "/api/v1/covers/42"
			body, contentType, err := c.Assets().Fetch(context.Background(), target)
			if err == nil {
				t.Fatalf("Fetch on a %d returned %q and no error", tc.status, body)
			}
			if body != nil {
				t.Fatalf("body = %q, want nil on error", body)
			}
			if contentType != "" {
				t.Fatalf("Content-Type = %q, want empty on error", contentType)
			}
			apiErr := asAPIError(t, err)
			if apiErr.StatusCode != tc.status {
				t.Fatalf("StatusCode = %d, want %d", apiErr.StatusCode, tc.status)
			}
			if apiErr.Message != tc.wantMsg {
				t.Fatalf("Message = %q, want %q", apiErr.Message, tc.wantMsg)
			}
			if apiErr.Path != target {
				t.Fatalf("Path = %q, want %q", apiErr.Path, target)
			}
		})
	}
}

func TestAssetsFetch_RejectsUnbuildableURL(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{}`)
	})

	c := newClient(t, srv.URL)
	body, contentType, err := c.Assets().Fetch(context.Background(), "://not-a-url")
	if err == nil {
		t.Fatalf("Fetch(://not-a-url) returned %q (%q) and no error", body, contentType)
	}
	if !strings.Contains(err.Error(), "build asset request") {
		t.Fatalf("error = %q, want it to name the failed step", err)
	}
	if rec.count() != 0 {
		t.Fatalf("server received %d requests for an unbuildable URL, want 0", rec.count())
	}
}

// ---------------------------------------------------------------------------
// Malformed JSON and transport failures must never look like success
// ---------------------------------------------------------------------------

func TestMalformedJSONIsADecodeError(t *testing.T) {
	cases := []struct {
		name string
		call func(*sdk.Client) error
	}{
		{name: "health", call: func(c *sdk.Client) error {
			_, err := c.Health(context.Background())
			return err
		}},
		{name: "movies list", call: func(c *sdk.Client) error {
			_, err := c.Movies().List(context.Background(), sdk.ListOptions{})
			return err
		}},
		{name: "movie get", call: func(c *sdk.Client) error {
			_, err := c.Movies().Get(context.Background(), 42)
			return err
		}},
		{name: "stats", call: func(c *sdk.Client) error {
			_, err := c.Movies().Stats(context.Background())
			return err
		}},
		{name: "providers list", call: func(c *sdk.Client) error {
			_, err := c.Providers().List(context.Background())
			return err
		}},
		{name: "streams", call: func(c *sdk.Client) error {
			_, err := c.Versions().Streams(context.Background(), 700)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Truncated JSON: the exact shape a crashed or truncated response takes.
			srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, `{"status":"ok", "movies": [}`)
			})

			c := newClient(t, srv.URL)
			err := tc.call(c)
			if err == nil {
				t.Fatal("malformed JSON decoded without an error")
			}
			if !strings.Contains(err.Error(), "decode") {
				t.Fatalf("error = %q, want it to name the decode step", err)
			}
			if sdk.IsNotFound(err) {
				t.Fatalf("IsNotFound(%v) = true for a decode error, want false", err)
			}
		})
	}
}

func TestMalformedJSONReturnsNilValueNotEmptyStruct(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `not json at all`)
	})

	c := newClient(t, srv.URL)

	movie, err := c.Movies().Get(context.Background(), 42)
	if err == nil {
		t.Fatal("Get on a non-JSON body returned no error")
	}
	if movie != nil {
		t.Fatalf("Get returned a non-nil movie with an error: %+v", movie)
	}

	health, err := c.Health(context.Background())
	if err == nil {
		t.Fatal("Health on a non-JSON body returned no error")
	}
	if health != nil {
		t.Fatalf("Health returned a non-nil body with an error: %+v", health)
	}

	list, err := c.Providers().List(context.Background())
	if err == nil {
		t.Fatal("Providers().List on a non-JSON body returned no error")
	}
	if list != nil {
		t.Fatalf("Providers().List returned a non-nil list with an error: %+v", list)
	}
}

// ---------------------------------------------------------------------------
// Context handling
// ---------------------------------------------------------------------------

func TestCanceledContextFails(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"status":"ok"}`)
	})

	c := newClient(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	health, err := c.Health(ctx)
	if err == nil {
		t.Fatalf("Health with a cancelled context returned %+v and no error", health)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want it to wrap context.Canceled", err)
	}
	if rec.count() != 0 {
		t.Fatalf("server received %d requests, want 0: the context was already cancelled", rec.count())
	}
}

func TestCanceledContextPropagatesMidRequest(t *testing.T) {
	received := make(chan struct{})
	release := make(chan struct{})
	srv, _ := newServer(t, func(_ http.ResponseWriter, r *http.Request) {
		close(received)
		// Block until the client aborts, then let the handler return so httptest can
		// shut down without waiting on a wedged request.
		<-r.Context().Done()
		close(release)
	})

	c := newClient(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := c.Movies().List(ctx, sdk.ListOptions{})
		errCh <- err
	}()

	select {
	case <-received:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("the server never received the request")
	}
	cancel()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("List returned no error after the context was cancelled mid-request")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want it to wrap context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("List did not return after the context was cancelled")
	}

	select {
	case <-release:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never observed the cancellation")
	}
}

func TestDeadlineExceededFails(t *testing.T) {
	stop := make(chan struct{})
	srv, _ := newServer(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	})
	t.Cleanup(func() { close(stop) })

	c := newClient(t, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	stats, err := c.Movies().Stats(ctx)
	if err == nil {
		t.Fatalf("Stats with an expired deadline returned %+v and no error", stats)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want it to wrap context.DeadlineExceeded", err)
	}
}

// ---------------------------------------------------------------------------
// Concurrency: the client is documented as safe to share, and -race is the judge
// ---------------------------------------------------------------------------

func TestClientIsSafeForConcurrentUse(t *testing.T) {
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			writeJSON(w, http.StatusOK, `{"status":"ok"}`)
		case "/api/v1/movies/42":
			writeJSON(w, http.StatusOK, movieDetailJSON)
		case "/api/v1/stats":
			writeJSON(w, http.StatusOK, statsJSON)
		default:
			writeJSON(w, http.StatusOK, moviesEnvelopeJSON)
		}
	})

	c := newClient(t, srv.URL)
	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			ctx := context.Background()
			if _, err := c.Health(ctx); err != nil {
				t.Errorf("worker %d Health: %v", i, err)
				return
			}
			if _, err := c.Movies().Get(ctx, 42); err != nil {
				t.Errorf("worker %d Get: %v", i, err)
				return
			}
			if _, err := c.Movies().Stats(ctx); err != nil {
				t.Errorf("worker %d Stats: %v", i, err)
				return
			}
		}(i)
	}
	wg.Wait()

	if want := workers * 3; rec.count() != want {
		t.Fatalf("server received %d requests, want %d", rec.count(), want)
	}
}
