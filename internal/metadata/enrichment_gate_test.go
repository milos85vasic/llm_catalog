package metadata

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/parser"

	_ "modernc.org/sqlite"
)

// providerHits records which stand-in provider was asked, in order.
//
// The stand-ins are real HTTP servers, not mocks of this package's own code: the point of
// these tests is that a provider the operator switched off produces no request at all, and
// only a request-level observation can prove that.
type providerHits struct {
	mu    sync.Mutex
	order []string
}

func (h *providerHits) record(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.order = append(h.order, name)
}

func (h *providerHits) count(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	hits := 0
	for _, recorded := range h.order {
		if recorded == name {
			hits++
		}
	}
	return hits
}

func (h *providerHits) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.order))
	copy(out, h.order)
	return out
}

// gateTestClients builds a TMDB client whose server answers every request with 500 and an
// OMDb client whose server answers with a complete movie, both recorded in hits.
//
// The TMDB failure is deliberate: it is the only way to reach the OMDb rung of the ladder,
// so "was OMDB called?" becomes observable in a single Enrich call.
func gateTestClients(t *testing.T, hits *providerHits) (*TMDBClient, *OMDBClient) {
	t.Helper()

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.record(ProviderIDTMDB)
		http.Error(w, `{"status_message":"tmdb is down"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(tmdbSrv.Close)

	omdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.record(ProviderIDOMDB)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Response": "True", "Title": "Gate Film", "Year": "1994",
			"imdbID": "tt0110912", "Plot": "A film used to prove the enablement gate works.",
			"Language": "English", "Runtime": "154 min", "Genre": "Drama",
			"Actors": "An Actor", "Poster": "N/A", "imdbRating": "8.5",
			"Released": "10 Sep 1994", "Rated": "R", "Metascore": "70",
			"Ratings": []map[string]string{{"Source": "Rotten Tomatoes", "Value": "90%"}},
		})
	}))
	t.Cleanup(omdbSrv.Close)

	tmdbClient := NewTMDBClient(config.TMDB{
		APIKey: "k", BaseURL: tmdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5,
	})
	omdbClient := NewOMDBClient(config.OMDB{
		APIKeys: []string{"k1"}, BaseURL: omdbSrv.URL, RateLimitPerSecond: 1000, TimeoutSeconds: 5,
	})
	return tmdbClient, omdbClient
}

// gateEnricher builds an enricher over the two stand-in providers with the given gate.
func gateEnricher(t *testing.T, hits *providerHits, enabled ProviderEnabledFunc) *Enricher {
	t.Helper()
	psm := newFallbackPSM(t)
	tmdbClient, omdbClient := gateTestClients(t, hits)
	enricher := NewEnricher(tmdbClient, omdbClient, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7})
	return enricher.SetProviderEnabled(enabled)
}

// TestEnrichmentGate_DisabledProviderIsNotCalled is the contract of the operator switch: a
// provider that is switched off must not be called at all, and a provider that is switched
// on must still be called exactly as before.
func TestEnrichmentGate_DisabledProviderIsNotCalled(t *testing.T) {
	t.Run("disabled omdb is skipped", func(t *testing.T) {
		hits := &providerHits{}
		enricher := gateEnricher(t, hits, func(providerID string) bool {
			// TMDB is allowed and fails, OMDB is switched off by the operator.
			return providerID == ProviderIDTMDB
		})

		movie, err := enricher.Enrich(t.Context(),
			&parser.ParsedFilename{Title: "Gate Film", Year: 1994, Confidence: 0.95}, nil)

		if err == nil {
			t.Fatalf("enrichment succeeded with the only working provider disabled: got %+v", movie)
		}
		if hits.count(ProviderIDOMDB) != 0 {
			t.Fatalf("disabled provider %q was called %d time(s); a switched-off provider must not be called (order %v)",
				ProviderIDOMDB, hits.count(ProviderIDOMDB), hits.snapshot())
		}
		if hits.count(ProviderIDTMDB) == 0 {
			t.Fatalf("enabled provider %q was never called (order %v)", ProviderIDTMDB, hits.snapshot())
		}
	})

	t.Run("enabled omdb is called", func(t *testing.T) {
		hits := &providerHits{}
		enricher := gateEnricher(t, hits, func(string) bool { return true })

		movie, err := enricher.Enrich(t.Context(),
			&parser.ParsedFilename{Title: "Gate Film", Year: 1994, Confidence: 0.95}, nil)

		if err != nil {
			t.Fatalf("enrichment failed with every provider enabled: %v", err)
		}
		if movie == nil || movie.CanonicalTitle == "" {
			t.Fatalf("expected an OMDB-sourced movie, got %+v", movie)
		}
		if hits.count(ProviderIDOMDB) == 0 {
			t.Fatalf("enabled provider %q was never called (order %v)", ProviderIDOMDB, hits.snapshot())
		}
		if got := strings.Join(hits.snapshot(), ","); got != ProviderIDTMDB+","+ProviderIDOMDB {
			t.Fatalf("provider order = %q, want tmdb then omdb", got)
		}
	})
}

// TestEnrichmentGate_NoGateKeepsEveryProviderUsable pins the historical behaviour: an
// enricher that was never handed a gate (every construction site before the registry, and
// every focused test) must keep consulting the providers it was configured with.
func TestEnrichmentGate_NoGateKeepsEveryProviderUsable(t *testing.T) {
	hits := &providerHits{}
	psm := newFallbackPSM(t)
	tmdbClient, omdbClient := gateTestClients(t, hits)
	enricher := NewEnricher(tmdbClient, omdbClient, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7})

	if _, err := enricher.Enrich(t.Context(),
		&parser.ParsedFilename{Title: "Gate Film", Year: 1994, Confidence: 0.95}, nil); err != nil {
		t.Fatalf("enrichment failed without a gate: %v", err)
	}
	if hits.count(ProviderIDOMDB) == 0 {
		t.Fatalf("without a gate every configured provider must stay reachable (order %v)", hits.snapshot())
	}
}

// TestEnrichmentGate_DisabledProviderIsNotStateChecked proves the skip happens before any
// provider bookkeeping: a disabled provider must not have its cooldown state touched by a
// call that never happens, or disabling a provider would still mutate its health.
func TestEnrichmentGate_DisabledProviderIsNotStateChecked(t *testing.T) {
	hits := &providerHits{}
	psm := newFallbackPSM(t)
	tmdbClient, omdbClient := gateTestClients(t, hits)
	enricher := NewEnricher(tmdbClient, omdbClient, nil, nil, nil, nil, nil, psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7}).
		SetProviderEnabled(func(providerID string) bool { return providerID != ProviderIDTMDB })

	if movie, err := enricher.Enrich(t.Context(),
		&parser.ParsedFilename{Title: "Gate Film", Year: 1994, Confidence: 0.95}, nil); err != nil {
		t.Fatalf("enrichment failed with TMDB disabled but OMDb enabled: %v", err)
	} else if movie == nil {
		t.Fatal("expected the enabled OMDb provider to supply the movie, got nil")
	}
	if hits.count(ProviderIDTMDB) != 0 {
		t.Fatalf("disabled provider %q was called (order %v)", ProviderIDTMDB, hits.snapshot())
	}

	var state *db.ProviderState
	state, err := psm.GetProviderState(ProviderIDTMDB)
	if err != nil {
		t.Fatalf("get provider state: %v", err)
	}
	if state.ConsecutiveFailures != 0 {
		t.Errorf("consecutive_failures = %d for a provider that was never called, want 0",
			state.ConsecutiveFailures)
	}
}
