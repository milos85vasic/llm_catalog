package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-catalog/internal/config"
)

// ============================================================================
// Fanart.tv Client Tests
//
// Every test drives the real client over a real TCP socket served by
// httptest.NewServer. No mocks or stubs: the canned JSON is transported by the
// same http.Client the production code uses.
// ============================================================================

func newFanartTestClient(baseURL string) *FanartClient {
	return NewFanartClient(config.FanartTV{
		APIKey:             "fanart-test-key",
		BaseURL:            baseURL,
		TimeoutSeconds:     5,
		RateLimitPerSecond: 1000,
	})
}

const fanartArtworkJSON = `{
	"name": "The Gate",
	"themoviedb_id": 24929,
	"imdb_id": "tt0093075",
	"hdmovielogo": [
		{"id": "1", "url": "https://assets.fanart.tv/logo-en.png", "lang": "en", "likes": 4},
		{"id": "2", "url": "https://assets.fanart.tv/logo-de.png", "lang": "de", "likes": 99},
		{"id": "3", "url": "https://assets.fanart.tv/logo-en-better.png", "lang": "en", "likes": 17, "width": 800, "height": 310}
	],
	"movieposter": [
		{"id": "4", "url": "https://assets.fanart.tv/poster.png", "lang": "en", "likes": 2}
	],
	"movieart": [
		{"id": "5", "url": "https://assets.fanart.tv/clearart-fr.png", "lang": "fr", "likes": 40},
		{"id": "6", "url": "https://assets.fanart.tv/clearart-en.png", "lang": "en", "likes": 7}
	],
	"moviebackground": [
		{"id": "7", "url": "https://assets.fanart.tv/bg.png", "lang": "", "likes": 1}
	],
	"moviebanner": [
		{"id": "8", "url": "https://assets.fanart.tv/banner.png", "lang": "en", "likes": 3}
	],
	"moviedisc": [
		{"id": "9", "url": "https://assets.fanart.tv/disc-1.png", "lang": "en", "likes": 5, "disc_type": "bluray", "disc": "1", "rating": 4.5},
		{"id": "10", "url": "https://assets.fanart.tv/disc-2.png", "lang": "en", "likes": 12, "disc_type": "dvd"}
	],
	"moviethumb": [
		{"id": "11", "url": "https://assets.fanart.tv/thumb.png", "lang": "en", "likes": 0, "thumbnail": "https://assets.fanart.tv/thumb-tn.png"}
	]
}`

func TestNewFanartClient(t *testing.T) {
	cfg := config.FanartTV{
		APIKey:             "key",
		BaseURL:            "https://webservice.fanart.tv/v3",
		TimeoutSeconds:     11,
		RateLimitPerSecond: 3,
	}

	client := NewFanartClient(cfg)
	if client == nil {
		t.Fatal("NewFanartClient returned nil")
	}
	if client.cfg.BaseURL != "https://webservice.fanart.tv/v3" {
		t.Errorf("base URL not wired from config: %q", client.cfg.BaseURL)
	}
	if client.cfg.APIKey != "key" {
		t.Errorf("API key not wired from config: %q", client.cfg.APIKey)
	}
	if client.client == nil || client.rateLimiter == nil {
		t.Error("expected http client and rate limiter to be initialised")
	}
}

func TestFanartClient_GetMovieArt_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movies/24929" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("api-key"); got != "fanart-test-key" {
			t.Errorf("expected api-key header, got %q", got)
		}
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method: %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(fanartArtworkJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	art, err := newFanartTestClient(server.URL).GetMovieArt(context.Background(), 24929)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if art == nil {
		t.Fatal("expected artwork, got nil")
	}

	if art.Name != "The Gate" {
		t.Errorf("name = %q, want %q", art.Name, "The Gate")
	}
	if art.TheMovieDBID != 24929 {
		t.Errorf("themoviedb_id = %d, want 24929", art.TheMovieDBID)
	}
	if art.ImdbID != "tt0093075" {
		t.Errorf("imdb_id = %q, want %q", art.ImdbID, "tt0093075")
	}

	if len(art.HDMovieLogo) != 3 {
		t.Fatalf("hdmovielogo count = %d, want 3", len(art.HDMovieLogo))
	}
	if art.HDMovieLogo[2].Width != 800 || art.HDMovieLogo[2].Height != 310 {
		t.Errorf("logo dimensions not parsed: %+v", art.HDMovieLogo[2])
	}
	if len(art.MoviePoster) != 1 {
		t.Errorf("movieposter count = %d, want 1", len(art.MoviePoster))
	}
	if len(art.MovieArt) != 2 {
		t.Errorf("movieart count = %d, want 2", len(art.MovieArt))
	}
	if len(art.MovieBackground) != 1 {
		t.Errorf("moviebackground count = %d, want 1", len(art.MovieBackground))
	}
	if len(art.MovieBanner) != 1 {
		t.Errorf("moviebanner count = %d, want 1", len(art.MovieBanner))
	}
	if len(art.MovieThumb) != 1 || art.MovieThumb[0].Thumbnail == "" {
		t.Errorf("moviethumb not parsed: %+v", art.MovieThumb)
	}
	if len(art.MovieDisc) != 2 {
		t.Fatalf("moviedisc count = %d, want 2", len(art.MovieDisc))
	}
	if art.MovieDisc[0].DiscType != "bluray" || art.MovieDisc[0].Rating != 4.5 || art.MovieDisc[0].Disc != "1" {
		t.Errorf("disc fields not parsed: %+v", art.MovieDisc[0])
	}
}

func TestFanartClient_GetMovieArt_NotFoundIsNilWithoutError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		if _, err := w.Write([]byte(`{"error":"not found"}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	art, err := newFanartTestClient(server.URL).GetMovieArt(context.Background(), 99999999)
	if err != nil {
		t.Fatalf("404 must not be an error, got %v", err)
	}
	if art != nil {
		t.Fatalf("expected nil artwork on 404, got %+v", art)
	}
}

func TestFanartClient_GetMovieArt_StatusErrors(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		wantText string
	}{
		{"unauthorized", http.StatusUnauthorized, "fanart status 401"},
		{"forbidden", http.StatusForbidden, "fanart status 403"},
		{"rate limited", http.StatusTooManyRequests, "fanart status 429"},
		{"server error", http.StatusInternalServerError, "fanart status 500"},
		{"service unavailable", http.StatusServiceUnavailable, "fanart status 503"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.WriteHeader(tc.status)
			}))
			defer server.Close()

			art, err := newFanartTestClient(server.URL).GetMovieArt(context.Background(), 1)
			if err == nil {
				t.Fatalf("expected error for status %d", tc.status)
			}
			if art != nil {
				t.Errorf("expected nil artwork on error, got %+v", art)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantText)
			}
			if requests != 1 {
				t.Errorf("fanart has no key rotation: expected 1 request, got %d", requests)
			}
		})
	}
}

func TestFanartClient_GetMovieArt_MalformedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"name": "The Gate", "hdmovielogo": [`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	art, err := newFanartTestClient(server.URL).GetMovieArt(context.Background(), 24929)
	if err == nil {
		t.Fatal("expected decode error for truncated JSON")
	}
	if art != nil {
		t.Errorf("expected nil artwork on decode failure, got %+v", art)
	}
	if !strings.Contains(err.Error(), "decode fanart") {
		t.Errorf("error = %q, want it to mention decode fanart", err.Error())
	}
}

func TestFanartClient_GetMovieArt_ContextCancelled(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	refused, err := newFanartTestClient(server.URL).GetMovieArt(ctx, 1)
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
	if refused != nil {
		t.Errorf("expected nil artwork, got %+v", refused)
	}
}

func TestFanartClient_GetBestLogo_PrefersEnglishThenMostLikes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(fanartArtworkJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	logo, err := newFanartTestClient(server.URL).GetBestLogo(context.Background(), 24929)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// The German logo has 99 likes but English wins on language preference.
	if logo != "https://assets.fanart.tv/logo-en-better.png" {
		t.Errorf("logo = %q, want the highest-liked English logo", logo)
	}
}

func TestFanartClient_GetBestLogo_EmptyLangCountsAsEnglish(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"hdmovielogo":[
			{"url":"https://x/en.png","lang":"en","likes":1},
			{"url":"https://x/nolang.png","lang":"","likes":9}
		]}`
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	logo, err := newFanartTestClient(server.URL).GetBestLogo(context.Background(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if logo != "https://x/nolang.png" {
		t.Errorf("logo = %q, want the empty-lang entry (treated as language-neutral)", logo)
	}
}

func TestFanartClient_GetBestLogo_FallsBackToFirstWhenNoEnglish(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"hdmovielogo":[
			{"url":"https://x/fr.png","lang":"fr","likes":2},
			{"url":"https://x/de.png","lang":"de","likes":50}
		]}`
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	logo, err := newFanartTestClient(server.URL).GetBestLogo(context.Background(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Documented fallback: first entry when no English candidate exists.
	if logo != "https://x/fr.png" {
		t.Errorf("logo = %q, want first entry %q", logo, "https://x/fr.png")
	}
}

func TestFanartClient_GetBestLogo_NoArtwork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"name":"No Art","hdmovielogo":[]}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	logo, err := newFanartTestClient(server.URL).GetBestLogo(context.Background(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if logo != "" {
		t.Errorf("logo = %q, want empty string", logo)
	}
}

func TestFanartClient_GetBestLogo_NotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	logo, err := newFanartTestClient(server.URL).GetBestLogo(context.Background(), 1)
	if err != nil {
		t.Fatalf("404 must not be an error for GetBestLogo, got %v", err)
	}
	if logo != "" {
		t.Errorf("logo = %q, want empty string", logo)
	}
}

func TestFanartClient_GetBestLogo_PropagatesError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	logo, err := newFanartTestClient(server.URL).GetBestLogo(context.Background(), 1)
	if err == nil {
		t.Fatal("expected error to propagate from GetMovieArt")
	}
	if logo != "" {
		t.Errorf("logo = %q, want empty string on error", logo)
	}
}

func TestFanartClient_GetBestClearart_PrefersEnglish(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(fanartArtworkJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	clearart, err := newFanartTestClient(server.URL).GetBestClearart(context.Background(), 24929)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// French clearart has 40 likes, English 7 — English still wins.
	if clearart != "https://assets.fanart.tv/clearart-en.png" {
		t.Errorf("clearart = %q, want the English entry", clearart)
	}
}

func TestFanartClient_GetBestClearart_None(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"name":"No Art","movieart":[]}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	clearart, err := newFanartTestClient(server.URL).GetBestClearart(context.Background(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if clearart != "" {
		t.Errorf("clearart = %q, want empty string", clearart)
	}
}

func TestFanartClient_GetBestDiscart_PicksHighestLikes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(fanartArtworkJSON)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	discart, err := newFanartTestClient(server.URL).GetBestDiscart(context.Background(), 24929)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Disc art is not language filtered: the 12-like entry wins.
	if discart != "https://assets.fanart.tv/disc-2.png" {
		t.Errorf("discart = %q, want the most-liked disc", discart)
	}
}

func TestFanartClient_GetBestDiscart_Empty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"name":"No Discs","moviedisc":[]}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	discart, err := newFanartTestClient(server.URL).GetBestDiscart(context.Background(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if discart != "" {
		t.Errorf("discart = %q, want empty string", discart)
	}
}

func TestFanartImage_JSONRoundTrip(t *testing.T) {
	const raw = `{"id":"1","url":"https://x/a.png","lang":"en","likes":3,"season":"2","thumbnail":"https://x/t.png","height":1000,"width":680,"disc_type":"bluray","disc":"1","rating":4.25}`

	var img FanartImage
	if err := json.Unmarshal([]byte(raw), &img); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if img.ID != "1" || img.URL != "https://x/a.png" || img.Lang != "en" || img.Likes != 3 {
		t.Errorf("core fields wrong: %+v", img)
	}
	if img.Season != "2" || img.Thumbnail != "https://x/t.png" || img.Height != 1000 || img.Width != 680 {
		t.Errorf("extra fields wrong: %+v", img)
	}
	if img.DiscType != "bluray" || img.Disc != "1" || img.Rating != 4.25 {
		t.Errorf("disc fields wrong: %+v", img)
	}
}
