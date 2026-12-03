package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/parser"

	_ "modernc.org/sqlite"
)

// TestOMDBStatusError_Classification proves that a legitimate "no match" is
// distinguishable from a credential failure. Conflating them either masks a bad
// API key or (the bug this guards) treats ordinary misses as provider outages.
func TestOMDBStatusError_Classification(t *testing.T) {
	notFoundMessages := []string{"Movie not found!", "movie not found!", "Incorrect IMDb ID."}
	for _, msg := range notFoundMessages {
		err := omdbStatusError(msg)
		if !isNotFound(err) {
			t.Errorf("omdbStatusError(%q) should be a not-found outcome, got: %v", msg, err)
		}
	}

	failureMessages := []string{"Invalid API key!", "Request limit reached!", "Error getting data."}
	for _, msg := range failureMessages {
		err := omdbStatusError(msg)
		if err == nil {
			t.Errorf("omdbStatusError(%q) should be an error", msg)
			continue
		}
		if isNotFound(err) {
			t.Errorf("omdbStatusError(%q) must NOT be treated as not-found: %v", msg, err)
		}
	}
}

// TestEnricher_NotFoundDoesNotCoolDownProvider is the regression test for a real
// data-quality bug: every obscure title that TMDB simply had no match for was
// recorded as a provider *failure*. Enough misses pushed the provider into
// cooldown, after which unrelated titles were skipped entirely ("TMDB provider
// not ready ... skipping") and silently lost their metadata.
func TestEnricher_NotFoundDoesNotCoolDownProvider(t *testing.T) {
	// A TMDB stub that always answers correctly with an empty result set.
	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"page":1,"results":[],"total_results":0,"total_pages":0}`))
	}))
	defer tmdbServer.Close()

	database, err := db.Open(filepath.Join(t.TempDir(), "health.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	psm := db.NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		t.Fatalf("ensure tables: %v", err)
	}

	tmdbClient := NewTMDBClient(config.TMDB{
		APIKey:             "test-key",
		BaseURL:            tmdbServer.URL,
		RateLimitPerSecond: 1000,
		TimeoutSeconds:     5,
	})

	enricher := NewEnricher(tmdbClient, nil, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7})

	// Far more misses than the failure threshold that triggered the cooldown.
	const misses = 12
	for i := 0; i < misses; i++ {
		_, _ = enricher.Enrich(context.Background(),
			&parser.ParsedFilename{Title: "An Obscure Film", Year: 1974, Confidence: 0.95}, nil)
	}

	state, err := psm.GetProviderState("tmdb")
	if err != nil {
		t.Fatalf("get provider state: %v", err)
	}
	if state.State != db.ProviderStateHealthy {
		t.Errorf("tmdb state = %q after %d no-match answers, want %s (a miss is not a failure)",
			state.State, misses, db.ProviderStateHealthy)
	}
	if state.ConsecutiveFailures != 0 {
		t.Errorf("consecutive_failures = %d after only no-match answers, want 0", state.ConsecutiveFailures)
	}

	// The provider must still be usable for the next title.
	ready, err := psm.IsProviderReady("tmdb")
	if err != nil {
		t.Fatalf("IsProviderReady: %v", err)
	}
	if !ready {
		t.Error("tmdb should remain ready after no-match answers, but it was cooled down")
	}
}

// TestEnricher_ServerErrorStillCountsAsFailure is the counter-test: a genuine
// provider outage must still be recorded, or the cooldown logic would be dead.
func TestEnricher_ServerErrorStillCountsAsFailure(t *testing.T) {
	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"status_message":"internal error"}`, http.StatusInternalServerError)
	}))
	defer tmdbServer.Close()

	database, err := db.Open(filepath.Join(t.TempDir(), "fail.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	psm := db.NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		t.Fatalf("ensure tables: %v", err)
	}

	tmdbClient := NewTMDBClient(config.TMDB{
		APIKey:             "test-key",
		BaseURL:            tmdbServer.URL,
		RateLimitPerSecond: 1000,
		TimeoutSeconds:     5,
	})
	enricher := NewEnricher(tmdbClient, nil, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7})

	_, _ = enricher.Enrich(context.Background(),
		&parser.ParsedFilename{Title: "Broken Backend", Year: 2020, Confidence: 0.95}, nil)

	state, err := psm.GetProviderState("tmdb")
	if err != nil {
		t.Fatalf("get provider state: %v", err)
	}
	if state.ConsecutiveFailures == 0 {
		t.Error("a 500 from the provider must still be recorded as a failure")
	}
}
