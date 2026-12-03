package providerruntime_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/metadata"
	"llm-catalog/internal/parser"
	"llm-catalog/internal/providerruntime"
	"llm-catalog/internal/providers"
	"llm-catalog/pkg/provider"

	_ "modernc.org/sqlite"
)

// defaultPriorities is what `catalog providers list` must show for an operator who has
// never changed anything.
var defaultPriorities = map[string]int{
	providers.ProviderTMDB:      providers.PriorityTMDB,
	providers.ProviderOMDB:      providers.PriorityOMDB,
	providers.ProviderTrakt:     providers.PriorityTrakt,
	providers.ProviderWatchmode: providers.PriorityWatchmode,
	providers.ProviderSimkl:     providers.PrioritySimkl,
	providers.ProviderFanart:    providers.PriorityFanart,
	providers.ProviderLLM:       providers.PriorityLLM,
}

// newTestDatabase opens a migrated catalogue database in a temporary directory. The
// provider settings table is created by the migration, which is exactly what a fresh
// install does before the first scan.
func newTestDatabase(t *testing.T) *sql.DB {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "providers.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(database); err != nil {
		t.Fatalf("migrate database: %v", err)
	}
	return database
}

// testConfig is a configuration in which every built-in provider has usable credentials,
// with TMDB and OMDb pointed at stand-in HTTP servers so no test reaches the internet.
func testConfig(tmdbURL, omdbURL string) *config.Config {
	return &config.Config{
		TMDB: config.TMDB{
			APIKey:             "tmdb-key",
			BaseURL:            tmdbURL,
			ImageBaseURL:       "https://image.tmdb.org/t/p",
			RateLimitPerSecond: 1000,
			TimeoutSeconds:     5,
		},
		OMDB: config.OMDB{
			APIKey:             "omdb-key",
			APIKeys:            []string{"omdb-key"},
			BaseURL:            omdbURL,
			RateLimitPerSecond: 1000,
			TimeoutSeconds:     5,
		},
		Trakt:     config.Trakt{ClientID: "trakt-id", BaseURL: "http://127.0.0.1:1", RateLimitPerSecond: 1000, TimeoutSeconds: 1},
		Watchmode: config.Watchmode{APIKey: "watchmode-key", BaseURL: "http://127.0.0.1:1", RateLimitPerSecond: 1000, TimeoutSeconds: 1},
		Simkl:     config.Simkl{ClientID: "simkl-id", BaseURL: "http://127.0.0.1:1", RateLimitPerSecond: 1000, TimeoutSeconds: 1},
		FanartTV:  config.FanartTV{APIKey: "fanart-key", BaseURL: "http://127.0.0.1:1", RateLimitPerSecond: 1000, TimeoutSeconds: 1},
		// An empty LLM config path keeps the llm provider dormant with the reason that
		// names what to set, which is the default for a service that wires no executor.
		LLM: config.LLM{ConfigPath: ""},
	}
}

// newRegistry builds the registry the way cmd/api-gin and cmd/catalog do.
func newRegistry(t *testing.T, cfg *config.Config, database *sql.DB, opts ...providers.Option) *provider.Registry {
	t.Helper()
	registry := provider.NewRegistry(db.NewProviderSettingsStore(database))
	if err := providerruntime.RegisterDefaults(context.Background(), registry, cfg, nil, opts...); err != nil {
		t.Fatalf("RegisterDefaults: %v", err)
	}
	if err := registry.Load(context.Background()); err != nil {
		t.Fatalf("registry.Load: %v", err)
	}
	return registry
}

// TestRegisterDefaultsServesAllSevenProviders is the regression test for the state this
// package replaces: a store-backed registry that listed nothing, because the built-in
// providers were never registered into it.
func TestRegisterDefaultsServesAllSevenProviders(t *testing.T) {
	registry := newRegistry(t, testConfig("http://127.0.0.1:1", "http://127.0.0.1:1"), newTestDatabase(t))

	views := registry.List(context.Background())
	if len(views) != 7 {
		t.Fatalf("registered providers = %d, want 7", len(views))
	}

	byID := make(map[string]provider.View, len(views))
	for _, view := range views {
		byID[view.ID] = view
	}
	for id, priority := range defaultPriorities {
		view, found := byID[id]
		if !found {
			t.Errorf("provider %q is missing from the registry listing", id)
			continue
		}
		if view.Priority != priority {
			t.Errorf("%s priority = %d, want the configured default %d", id, view.Priority, priority)
		}
		if view.Source != provider.SourceBuiltin {
			t.Errorf("%s source = %q, want %q", id, view.Source, provider.SourceBuiltin)
		}
		if len(view.Capabilities) == 0 {
			t.Errorf("%s reports no capabilities", id)
		}
	}
}

// TestSimklIsRegisteredDisabledWithItsReason pins the operator-facing fact: Simkl is off by
// default and says why in words that identify the actual mistake (a Trakt client id pasted
// into simkl.client_id), so it is neither hidden nor silently "unhealthy".
func TestSimklIsRegisteredDisabledWithItsReason(t *testing.T) {
	registry := newRegistry(t, testConfig("http://127.0.0.1:1", "http://127.0.0.1:1"), newTestDatabase(t))

	ctx := context.Background()
	view, found := registry.Get(ctx, providers.ProviderSimkl)
	if !found {
		t.Fatal("simkl is not registered")
	}
	if view.Enabled {
		t.Error("simkl must be registered disabled by default")
	}
	if !strings.Contains(view.Health.Reason, "client_id_failed") {
		t.Errorf("simkl health reason must name the client_id_failed failure, got %q", view.Health.Reason)
	}
	if view.Health.State != provider.HealthDisabled {
		t.Errorf("simkl health state = %q, want %q", view.Health.State, provider.HealthDisabled)
	}
}

// TestLoadAppliesPersistedOverridesAcrossRegistries proves the store is wired through: a
// switch flipped on one registry is what the next process (a restart, or another command)
// reads back.
func TestLoadAppliesPersistedOverridesAcrossRegistries(t *testing.T) {
	database := newTestDatabase(t)
	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	ctx := context.Background()

	registry := newRegistry(t, cfg, database)
	if err := registry.SetEnabled(ctx, providers.ProviderOMDB, false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	if err := registry.SetPriority(ctx, providers.ProviderOMDB, 5); err != nil {
		t.Fatalf("SetPriority: %v", err)
	}

	restarted := newRegistry(t, cfg, database)
	view, found := restarted.Get(ctx, providers.ProviderOMDB)
	if !found {
		t.Fatal("omdb is not registered after restart")
	}
	if view.Enabled {
		t.Error("omdb was enabled after restart, but the operator disabled it")
	}
	if view.Priority != 5 {
		t.Errorf("omdb priority = %d after restart, want the persisted 5", view.Priority)
	}

	// The enricher's predicate must read the same state, or the switch would be decoration.
	if providerruntime.EnabledFunc(restarted)(providers.ProviderOMDB) {
		t.Error("the enablement predicate reports a disabled provider as enabled")
	}
	if !providerruntime.EnabledFunc(restarted)(providers.ProviderTMDB) {
		t.Error("the enablement predicate reports an untouched provider as disabled")
	}
}

// TestEnricherProviderIDsAreRegistered guards the one place the wiring could fail open: the
// enricher asks the predicate about ids it knows as constants. An id that is not registered
// can never be disabled, so a mismatch would make `providers disable` silently ineffective.
func TestEnricherProviderIDsAreRegistered(t *testing.T) {
	registry := newRegistry(t, testConfig("http://127.0.0.1:1", "http://127.0.0.1:1"), newTestDatabase(t))

	ctx := context.Background()
	for _, id := range []string{
		metadata.ProviderIDTMDB,
		metadata.ProviderIDOMDB,
		metadata.ProviderIDTrakt,
		metadata.ProviderIDWatchmode,
		metadata.ProviderIDSimkl,
		metadata.ProviderIDFanart,
		metadata.ProviderIDLLM,
	} {
		if _, found := registry.Get(ctx, id); !found {
			t.Errorf("the enricher asks about provider %q, which the registry does not know", id)
		}
	}
}

// ---------------------------------------------------------------------------
// End-to-end: the registry decides, the enricher obeys.
// ---------------------------------------------------------------------------

// requestLog records, in order, which stand-in provider answered a call.
type requestLog struct {
	mu    sync.Mutex
	order []string
}

func (l *requestLog) record(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.order = append(l.order, name)
}

func (l *requestLog) count(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	hits := 0
	for _, recorded := range l.order {
		if recorded == name {
			hits++
		}
	}
	return hits
}

func (l *requestLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.order))
	copy(out, l.order)
	return out
}

// standInProviders starts the two HTTP servers the enrichment ladder actually talks to and
// returns their base URLs. TMDB always fails, which is what makes the OMDb rung reachable.
func standInProviders(t *testing.T, log *requestLog) (tmdbURL, omdbURL string) {
	t.Helper()

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.record(providers.ProviderTMDB)
		http.Error(w, `{"status_message":"tmdb is down"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(tmdbSrv.Close)

	omdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.record(providers.ProviderOMDB)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Response": "True", "Title": "Order Film", "Year": "1994",
			"imdbID": "tt0110912", "Plot": "A film used to prove the fallback order is intact.",
			"Language": "English", "Runtime": "154 min", "Genre": "Drama",
			"Actors": "An Actor", "Poster": "N/A", "imdbRating": "8.5",
			"Released": "10 Sep 1994", "Rated": "R", "Metascore": "70",
		})
	}))
	t.Cleanup(omdbSrv.Close)

	return tmdbSrv.URL, omdbSrv.URL
}

// newGatedEnricher builds the enricher cmd/catalog builds, over the stand-in providers, with
// the registry-driven predicate installed.
func newGatedEnricher(t *testing.T, cfg *config.Config, database *sql.DB, registry *provider.Registry) *metadata.Enricher {
	t.Helper()

	psm := db.NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		t.Fatalf("ensure provider state tables: %v", err)
	}

	enricher := metadata.NewEnricher(
		metadata.NewTMDB(cfg.TMDB),
		metadata.NewOMDB(cfg.OMDB),
		nil, nil, nil, nil, nil,
		psm,
		config.Scanner{MetadataConfidenceThreshold: 0.7},
	)
	return enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))
}

// TestDefaultConfigurationKeepsTheFallbackOrder proves the registry changes nothing for an
// operator who has not touched it: the ladder still asks TMDB first and OMDb second, and
// still produces the same movie.
func TestDefaultConfigurationKeepsTheFallbackOrder(t *testing.T) {
	log := &requestLog{}
	tmdbURL, omdbURL := standInProviders(t, log)
	cfg := testConfig(tmdbURL, omdbURL)
	database := newTestDatabase(t)

	registry := newRegistry(t, cfg, database)
	enricher := newGatedEnricher(t, cfg, database, registry)

	movie, err := enricher.Enrich(t.Context(),
		&parser.ParsedFilename{Title: "Order Film", Year: 1994, Confidence: 0.95}, nil)
	if err != nil {
		t.Fatalf("enrichment failed with the default configuration: %v", err)
	}
	if movie == nil || movie.CanonicalTitle != "Order Film" {
		t.Fatalf("enrichment returned %+v, want the OMDb-sourced fallback movie", movie)
	}
	if got := strings.Join(log.snapshot(), ","); got != providers.ProviderTMDB+","+providers.ProviderOMDB {
		t.Fatalf("provider call order = %q, want %q", got,
			providers.ProviderTMDB+","+providers.ProviderOMDB)
	}
}

// TestDisabledProviderIsNotCalledDuringEnrichment is the runtime half of the operator
// switch: disabling OMDb through the registry (exactly what `catalog providers disable omdb`
// and PATCH /api/v1/providers/omdb do) must stop the enricher calling it.
func TestDisabledProviderIsNotCalledDuringEnrichment(t *testing.T) {
	log := &requestLog{}
	tmdbURL, omdbURL := standInProviders(t, log)
	cfg := testConfig(tmdbURL, omdbURL)
	database := newTestDatabase(t)

	registry := newRegistry(t, cfg, database)
	if err := registry.SetEnabled(context.Background(), providers.ProviderOMDB, false); err != nil {
		t.Fatalf("SetEnabled(omdb, false): %v", err)
	}

	enricher := newGatedEnricher(t, cfg, database, registry)
	movie, err := enricher.Enrich(t.Context(),
		&parser.ParsedFilename{Title: "Order Film", Year: 1994, Confidence: 0.95}, nil)

	if err == nil {
		t.Fatalf("enrichment succeeded even though the only working provider was disabled: %+v", movie)
	}
	if hits := log.count(providers.ProviderOMDB); hits != 0 {
		t.Fatalf("disabled provider %q was called %d time(s) (order %v)",
			providers.ProviderOMDB, hits, log.snapshot())
	}
	if hits := log.count(providers.ProviderTMDB); hits == 0 {
		t.Fatalf("enabled provider %q was never called (order %v)", providers.ProviderTMDB, log.snapshot())
	}
}

// TestStockStoreRoundTripKeepsPriorityOrder proves an operator's priority change is stored and
// then honoured by the registry's own ordering, which is the order the listing and
// ByCapability report.
func TestStockStoreRoundTripKeepsPriorityOrder(t *testing.T) {
	database := newTestDatabase(t)
	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	ctx := context.Background()

	registry := newRegistry(t, cfg, database)
	if err := registry.SetPriority(ctx, providers.ProviderLLM, 1); err != nil {
		t.Fatalf("SetPriority(llm, 1): %v", err)
	}

	views := registry.List(ctx)
	if len(views) == 0 {
		t.Fatal("registry listing is empty")
	}
	if views[0].ID != providers.ProviderLLM {
		t.Fatalf("first listed provider = %q, want the re-prioritised %q", views[0].ID, providers.ProviderLLM)
	}
}

// Clearing a provider's failure state must actually move the cooldown into the past: that is
// the condition the 24-hour auto-reset waits for, so the next call is allowed and the next
// real result decides the state. Without this an operator who fixes a credential cannot retry.
func TestClearFailureState_MakesProviderReadyAgain(t *testing.T) {
	database := newTestDatabase(t)
	psm := db.NewProviderStateManager(database)

	if err := psm.InsertProviderState(&db.ProviderState{
		ProviderName:        "simkl",
		State:               db.ProviderStateAuthFailed,
		CooldownUntil:       time.Now().UTC().Add(24 * time.Hour),
		ConsecutiveFailures: 3,
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	ready, err := psm.IsProviderReady("simkl")
	if err != nil {
		t.Fatalf("IsProviderReady: %v", err)
	}
	if ready {
		t.Fatal("sanity: a provider in auth_failed with a future cooldown must not be ready")
	}

	if err := providerruntime.ClearFailureState(context.Background(), database, "simkl"); err != nil {
		t.Fatalf("ClearFailureState: %v", err)
	}

	state, err := psm.GetProviderState("simkl")
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !state.CooldownUntil.Before(time.Now().UTC()) {
		t.Fatalf("cooldown_until = %s, want a time in the past", state.CooldownUntil)
	}

	ready, err = psm.IsProviderReady("simkl")
	if err != nil {
		t.Fatalf("IsProviderReady after clear: %v", err)
	}
	if !ready {
		t.Fatal("provider must be ready again after clearing its failure state")
	}
}
