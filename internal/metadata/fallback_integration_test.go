package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/parser"

	_ "modernc.org/sqlite"
)

// ---------------------------------------------------------------------------
// Harness: a real ProviderStateManager on a real SQLite file, plus real HTTP
// servers standing in for the providers. No mocks of our own code.
// ---------------------------------------------------------------------------

func newFallbackPSM(t *testing.T) *db.ProviderStateManager {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "fallback.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	psm := db.NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		t.Fatalf("ensure tables: %v", err)
	}
	return psm
}

// tmdbDetailsPayload is a complete, valid TMDB details+credits response so that
// validateMovie can succeed.
func tmdbDetailsPayload(tmdbID int) map[string]any {
	return map[string]any{
		"id": tmdbID, "imdb_id": "tt0110912", "title": "Fallback Film",
		"original_title": "Fallback Film", "overview": "A film used to prove the fallback chain works end to end.",
		"tagline": "It falls back.", "release_date": "1994-09-10", "runtime": 154,
		"original_language": "en", "spoken_languages": []map[string]string{{"iso_639_1": "en"}},
		"origin_country": []string{"US"},
		"genres":         []map[string]any{{"id": 18, "name": "Drama"}},
		"poster_path":    "/poster.jpg", "backdrop_path": "/backdrop.jpg",
		"vote_average": 8.5, "vote_count": 100,
		"production_companies": []map[string]any{},
	}
}

func tmdbCreditsPayload() map[string]any {
	return map[string]any{
		"cast": []map[string]any{
			{"id": 1, "name": "An Actor", "character": "Lead", "order": 0, "profile_path": ""},
		},
		"crew": []map[string]any{
			{"id": 2, "name": "A Director", "job": "Director", "department": "Directing", "profile_path": ""},
		},
	}
}

// tmdbServer serves search/details/credits for the happy path, or the given
// failure status for every request.
func tmdbServer(t *testing.T, searchStatus int) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/search/movie", func(w http.ResponseWriter, r *http.Request) {
		if searchStatus != http.StatusOK {
			http.Error(w, `{"status_message":"boom"}`, searchStatus)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"page": 1, "total_results": 1, "total_pages": 1,
			"results": []map[string]any{
				{"id": 550, "title": "Fallback Film", "original_title": "Fallback Film",
					"release_date": "1994-09-10", "poster_path": "/poster.jpg",
					"backdrop_path": "/backdrop.jpg", "vote_average": 8.5, "vote_count": 100,
					"overview": "A film used to prove the fallback chain.", "genre_ids": []int{18}},
			},
		})
	})
	mux.HandleFunc("/movie/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case len(r.URL.Path) > len("/movie/") && r.URL.Path[len(r.URL.Path)-8:] == "/credits":
			_ = json.NewEncoder(w).Encode(tmdbCreditsPayload())
		default:
			_ = json.NewEncoder(w).Encode(tmdbDetailsPayload(550))
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// llmServer answers an OpenAI-compatible chat completion identifying a film.
func llmServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, `{"error":"nope"}`, status)
			return
		}
		content := `{"title":"Fallback Film","year":1994,"confidence":0.95,"reasoning":"test"}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": content}},
			},
			"usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func buildLLMClient(t *testing.T, baseURL string, psm *db.ProviderStateManager, enabled bool) *llm.Client {
	t.Helper()
	zero := new(int)
	cfg := &llm.LLMConfig{
		Providers: []llm.ProviderConfig{{
			Name: "deepseek-primary", Type: "deepseek", BaseURL: baseURL,
			APIKey: "test", Model: "deepseek-chat", MaxTokens: 256,
			Temperature: 0, QualityScore: 100, Enabled: enabled,
		}},
		Execution: llm.ExecutionConfig{
			Sequential: true, TimeoutSeconds: new(5), MaxRetries: zero,
		},
	}
	return llm.NewClient(cfg, psm)
}

// ---------------------------------------------------------------------------
// The degradation ladder. Each rung must keep the catalogue intact.
// ---------------------------------------------------------------------------

// Rung 1: TMDB is down, but OMDB can still describe the film, so the movie is
// catalogued completely instead of degrading.
func TestFallback_TMDBDown_OMDBStillSucceeds(t *testing.T) {
	psm := newFallbackPSM(t)
	tmdbSrv := tmdbServer(t, http.StatusInternalServerError)

	omdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Response": "True", "Title": "Fallback Film", "Year": "1994",
			"imdbID": "tt0110912", "Plot": "A film used to prove the fallback chain works.",
			"Language": "English", "Runtime": "154 min", "Genre": "Drama",
			"Actors": "An Actor", "Poster": "N/A", "imdbRating": "8.5",
			"Released": "10 Sep 1994", "Rated": "R", "Metascore": "70",
			"Ratings": []map[string]string{{"Source": "Rotten Tomatoes", "Value": "90%"}},
		})
	}))
	defer omdbSrv.Close()

	tmdbClient := NewTMDBClient(config.TMDB{
		APIKey: "k", BaseURL: tmdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5,
	})
	omdbClient := NewOMDBClient(config.OMDB{
		APIKeys: []string{"k1"}, BaseURL: omdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5,
	})

	enricher := NewEnricher(tmdbClient, omdbClient, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7})

	movie, err := enricher.Enrich(context.Background(),
		&parser.ParsedFilename{Title: "Fallback Film", Year: 1994, Confidence: 0.95}, nil)

	if err != nil {
		t.Fatalf("a TMDB outage must be survived via OMDB, got: %v", err)
	}
	if movie == nil {
		t.Fatal("expected a movie from the OMDB fallback, got nil")
	}
	if movie.CanonicalTitle == "" || movie.Year != 1994 {
		t.Errorf("fallback movie = %q (%d), want Fallback Film (1994)", movie.CanonicalTitle, movie.Year)
	}
	if movie.IMDBID == "" {
		t.Error("OMDB result should carry an IMDb id")
	}
}

// Rung 2: both metadata providers are down. The enricher reports an error (which
// the scanner turns into a partial entry) but must never panic or hang, and it
// must record both providers as unhealthy rather than silently swallowing it.
func TestFallback_AllMetadataDown_ReportsErrorNotPanic(t *testing.T) {
	psm := newFallbackPSM(t)
	tmdbSrv := tmdbServer(t, http.StatusInternalServerError)
	omdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer omdbSrv.Close()

	tmdbClient := NewTMDBClient(config.TMDB{APIKey: "k", BaseURL: tmdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5})
	omdbClient := NewOMDBClient(config.OMDB{APIKeys: []string{"k1"}, BaseURL: omdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5})
	enricher := NewEnricher(tmdbClient, omdbClient, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7})

	_, err := enricher.Enrich(context.Background(),
		&parser.ParsedFilename{Title: "Lost Film", Year: 1999, Confidence: 0.95}, nil)
	if err == nil {
		t.Fatal("expected an error when every provider is down")
	}

	tmdbState, _ := psm.GetProviderState("tmdb")
	if tmdbState.ConsecutiveFailures == 0 {
		t.Error("a TMDB outage must be recorded")
	}
}

// Rung 3: metadata is down but the LLM can identify the film. The LLM's answer
// then goes back through TMDB; when TMDB is healthy again that closes the loop.
func TestFallback_MetadataDown_LLMIdentifiesThenEnriches(t *testing.T) {
	psm := newFallbackPSM(t)

	// TMDB has no record of the raw filename title, but does know the title the
	// LLM names. That is the realistic recovery path: the model disambiguates a
	// messy filename, then the metadata provider resolves the clean title.
	mux := http.NewServeMux()
	mux.HandleFunc("/search/movie", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		if query != "Fallback Film" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": 1, "total_results": 0, "total_pages": 0, "results": []any{},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"page": 1, "total_results": 1, "total_pages": 1,
			"results": []map[string]any{
				{"id": 550, "title": "Fallback Film", "original_title": "Fallback Film",
					"release_date": "1994-09-10", "poster_path": "/poster.jpg",
					"backdrop_path": "/backdrop.jpg", "vote_average": 8.5, "vote_count": 100,
					"overview": "A film used to prove the fallback chain.", "genre_ids": []int{18}},
			},
		})
	})
	mux.HandleFunc("/movie/", func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Path) > 8 && r.URL.Path[len(r.URL.Path)-8:] == "/credits" {
			_ = json.NewEncoder(w).Encode(tmdbCreditsPayload())
			return
		}
		_ = json.NewEncoder(w).Encode(tmdbDetailsPayload(550))
	})
	tmdbSrv := httptest.NewServer(mux)
	t.Cleanup(tmdbSrv.Close)
	llmSrv := llmServer(t, http.StatusOK)

	tmdbClient := NewTMDBClient(config.TMDB{APIKey: "k", BaseURL: tmdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5})
	llmClient := buildLLMClient(t, llmSrv.URL, psm, true)

	enricher := NewEnricher(tmdbClient, nil, nil, nil, nil, nil, llmClient, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.9})

	// Low parse confidence forces the LLM rung.
	movie, err := enricher.Enrich(context.Background(),
		&parser.ParsedFilename{Title: "ambiguous", Year: 0, Confidence: 0.2}, nil)

	if err != nil {
		t.Fatalf("LLM rung should resolve this, got: %v", err)
	}
	if movie == nil || movie.TMDBID == 0 {
		t.Fatalf("expected an enriched movie via the LLM rung, got %+v", movie)
	}

	// Token accounting must capture the call. The enricher records chain health
	// under the logical name "llm" while the client records usage under the
	// concrete provider it used, so sum across providers rather than pinning one
	// implementation-specific key.
	var totalTokens int
	for _, name := range []string{"deepseek-primary", "llm"} {
		state, err := psm.GetProviderState(name)
		if err != nil {
			t.Fatalf("get provider state %q: %v", name, err)
		}
		totalTokens += state.TotalTokens
	}
	if totalTokens == 0 {
		states, _ := psm.GetAllProviderStates()
		for _, st := range states {
			t.Logf("provider=%q state=%q requests=%d tokens=%d failures=%d",
				st.ProviderName, st.State, st.TotalRequests, st.TotalTokens, st.TotalFailures)
		}
		t.Error("LLM token accounting did not record the call for any provider")
	}
}

// Rung 4: the LLM identifies a film that TMDB has no record of. The LLM worked,
// so it must NOT be cooled down — that bug used to take a healthy provider out
// of service for the rest of a scan.
func TestFallback_LLMSucceedsButTMDBHasNoMatch_LLMStaysHealthy(t *testing.T) {
	psm := newFallbackPSM(t)
	// TMDB resolves but returns no results.
	emptyTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"page": 1, "total_results": 0, "total_pages": 0, "results": []any{},
		})
	}))
	defer emptyTMDB.Close()
	llmSrv := llmServer(t, http.StatusOK)

	tmdbClient := NewTMDBClient(config.TMDB{APIKey: "k", BaseURL: emptyTMDB.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5})
	llmClient := buildLLMClient(t, llmSrv.URL, psm, true)

	enricher := NewEnricher(tmdbClient, nil, nil, nil, nil, nil, llmClient, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.9})

	_, _ = enricher.Enrich(context.Background(),
		&parser.ParsedFilename{Title: "ambiguous", Year: 0, Confidence: 0.2}, nil)

	llmState, err := psm.GetProviderState("deepseek-primary")
	if err != nil {
		t.Fatalf("get llm state: %v", err)
	}
	if llmState.State != db.ProviderStateHealthy {
		t.Errorf("llm state = %q: a TMDB miss must not be charged to the LLM", llmState.State)
	}
	if llmState.ConsecutiveFailures != 0 {
		t.Errorf("llm consecutive_failures = %d, want 0", llmState.ConsecutiveFailures)
	}
}

// Rung 5: a provider already known bad is skipped quickly instead of being
// retried on every file, so one broken provider cannot slow the whole scan.
func TestFallback_CooledProviderIsSkippedNotRetried(t *testing.T) {
	psm := newFallbackPSM(t)

	var tmdbHits int
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbHits++
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer tmdbSrv.Close()

	// Put TMDB into a long cooldown as a misconfiguration would.
	if err := psm.UpdateProviderStateAfterFailure("tmdb", http.StatusUnauthorized, "unauthorized"); err != nil {
		t.Fatalf("seed provider failure: %v", err)
	}

	tmdbClient := NewTMDBClient(config.TMDB{APIKey: "k", BaseURL: tmdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5})
	enricher := NewEnricher(tmdbClient, nil, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7})

	for range 5 {
		_, _ = enricher.Enrich(context.Background(),
			&parser.ParsedFilename{Title: "Anything", Year: 2000, Confidence: 0.95}, nil)
	}

	if tmdbHits != 0 {
		t.Errorf("TMDB was contacted %d times while in cooldown, want 0 (must skip, not retry)", tmdbHits)
	}
}

// Rung 6: a misconfigured endpoint (404) must take the provider out for a long
// time rather than being retried every backoff window.
func TestFallback_MisconfiguredProviderGetsLongCooldown(t *testing.T) {
	psm := newFallbackPSM(t)
	if err := psm.UpdateProviderStateAfterFailure("watchmode", http.StatusNotFound, "watchmode status 404"); err != nil {
		t.Fatalf("record failure: %v", err)
	}

	state, err := psm.GetProviderState("watchmode")
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	if state.State != db.ProviderStateAuthFailed {
		t.Errorf("state = %q for a 404, want %q (configuration faults do not self-heal)", state.State, db.ProviderStateAuthFailed)
	}

	ready, err := psm.IsProviderReady("watchmode")
	if err != nil {
		t.Fatalf("IsProviderReady: %v", err)
	}
	if ready {
		t.Error("a misconfigured provider must not be considered ready")
	}
}
