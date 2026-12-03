package v1_test

// HTTP-layer tests for the provider endpoints.
//
// Every test drives a real gin.Engine against a real SQLite database created by
// db.Open + db.Migrate, and goes through the same registry the production router
// builds. The only test double is the provider itself: the point under test is
// the API and its persistence, not any vendor's HTTP client.
//
// The provider routes are registered here exactly as cmd/api-gin/main.go
// registers them (and TestProviderRoutesAreWiredInMain checks that mirror), while
// the pre-existing routes are registered unmodified so the
// backward-compatibility assertions compare against the real handlers.

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	v1 "llm-catalog/internal/api/v1"
	"llm-catalog/internal/db"
	"llm-catalog/pkg/provider"
)

// fakeProvider is a provider whose identity, capabilities and health report are
// fixed by the test.
//
// It implements every capability method so a test can declare any capability set
// without the registry rejecting the registration as "declared but not
// implemented" - that validation is real and must stay real.
type fakeProvider struct {
	identity     provider.Identity
	capabilities []provider.Capability
	health       provider.Health
}

func (f *fakeProvider) Identity() provider.Identity            { return f.identity }
func (f *fakeProvider) Capabilities() []provider.Capability    { return f.capabilities }
func (f *fakeProvider) Health(context.Context) provider.Health { return f.health }

func (f *fakeProvider) Search(context.Context, provider.Query) ([]provider.Candidate, error) {
	return nil, nil
}

func (f *fakeProvider) Details(context.Context, provider.Ref) (*provider.Record, error) {
	return &provider.Record{}, nil
}

func (f *fakeProvider) Availability(context.Context, provider.Ref) ([]provider.Availability, error) {
	return nil, nil
}

func (f *fakeProvider) Artwork(context.Context, provider.Ref) ([]provider.Artwork, error) {
	return nil, nil
}

func (f *fakeProvider) Chat(context.Context, string) (string, error) { return "", nil }

// newProviderTestDB opens and migrates a real catalogue database, returning both
// the handle and its path so a test can close and reopen the same file.
func newProviderTestDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.db")
	database, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	if err := db.Migrate(database); err != nil {
		_ = database.Close()
		t.Fatalf("db.Migrate: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return path, database
}

// newProviderRouter mirrors the provider registrations of cmd/api-gin/main.go
// and registers the existing endpoints unchanged.
func newProviderRouter(t *testing.T, database *sql.DB, registry *provider.Registry) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	router := gin.New()
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	api := v1.NewProviderAPI(registry)
	v1group := router.Group("/api/v1")
	{
		// Pre-existing endpoints, registered exactly as production does.
		v1group.GET("/stats", v1.HandleStats(database))
		v1group.GET("/provider-states", v1.HandleProviderStates(database))

		// The endpoints under test.
		v1group.GET("/providers", api.List)
		v1group.GET("/providers/:id", api.Get)
		v1group.PATCH("/providers/:id", api.Patch)
	}
	return router
}

// newTestRegistry returns a registry over a real ProviderSettingsStore and the
// three providers every API test uses.
func newTestRegistry(t *testing.T, database *sql.DB) *provider.Registry {
	t.Helper()
	registry := provider.NewRegistry(db.NewProviderSettingsStore(database))
	registerTestProviders(t, registry)
	return registry
}

// registerTestProviders registers the fixture set: a healthy metadata provider,
// an availability provider whose credentials are rejected, and an artwork
// provider an operator has turned off. Priorities are non-sequential on purpose
// so ordering assertions mean something.
func registerTestProviders(t *testing.T, registry *provider.Registry) {
	t.Helper()
	providers := []provider.Provider{
		&fakeProvider{
			identity:     provider.Identity{ID: "simkl", Name: "Simkl", Version: "1.0.0", Kind: provider.KindAvailability},
			capabilities: []provider.Capability{provider.CapAvailability},
			health: provider.Health{
				State:  provider.HealthAuthFailed,
				Reason: "SIMKL_CLIENT_ID is not configured",
			},
		},
		&fakeProvider{
			identity:     provider.Identity{ID: "tmdb", Name: "TMDB", Version: "3", Kind: provider.KindMetadata},
			capabilities: []provider.Capability{provider.CapSearch, provider.CapDetails},
			health:       provider.Health{State: provider.HealthHealthy},
		},
		&fakeProvider{
			identity:     provider.Identity{ID: "fanart", Name: "Fanart.tv", Version: "3", Kind: provider.KindArtwork},
			capabilities: []provider.Capability{provider.CapArtwork},
			health:       provider.Health{State: provider.HealthUnknown},
		},
	}
	options := [][]provider.Option{
		{provider.WithPriority(5)},
		{provider.WithPriority(10)},
		{provider.WithPriority(20), provider.WithEnabled(false)},
	}
	for i, p := range providers {
		if err := registry.Register(p, options[i]...); err != nil {
			t.Fatalf("register %q: %v", p.Identity().ID, err)
		}
	}
}

// doJSON issues a request with a body. The shared do() helper in handlers_test.go
// sends no body, and PATCH needs one.
func doJSON(t *testing.T, router http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// providerListResponse is the documented list envelope.
type providerListResponse struct {
	Providers []v1.ProviderInfo `json:"providers"`
}

func idsOf(providers []v1.ProviderInfo) []string {
	ids := make([]string, 0, len(providers))
	for _, p := range providers {
		ids = append(ids, p.ID)
	}
	return ids
}

// TestListProvidersReturnsEveryProviderExactlyOnce covers the first requirement:
// all registered providers, disabled ones included, no duplicates, in
// priority-then-id order.
func TestListProvidersReturnsEveryProviderExactlyOnce(t *testing.T) {
	_, database := newProviderTestDB(t)
	registry := newTestRegistry(t, database)
	router := newProviderRouter(t, database, registry)

	rec := do(t, router, http.MethodGet, "/api/v1/providers")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	body := decode[providerListResponse](t, rec)
	if len(body.Providers) != 3 {
		t.Fatalf("provider count = %d, want 3 (%v)", len(body.Providers), idsOf(body.Providers))
	}

	seen := make(map[string]int, len(body.Providers))
	for _, p := range body.Providers {
		seen[p.ID]++
	}
	for _, want := range []string{"simkl", "tmdb", "fanart"} {
		if seen[want] != 1 {
			t.Fatalf("provider %q appears %d times, want exactly 1 (all: %v)", want, seen[want], idsOf(body.Providers))
		}
	}

	// Priority ascending, then id: that is the order enrichment will call them in.
	wantOrder := []string{"simkl", "tmdb", "fanart"}
	for i, want := range wantOrder {
		if body.Providers[i].ID != want {
			t.Fatalf("order = %v, want %v", idsOf(body.Providers), wantOrder)
		}
	}

	// The disabled provider must be listed, and must say so.
	fanart := body.Providers[2]
	if fanart.Enabled {
		t.Fatal("fanart enabled = true, want false: a disabled provider must still be listed and must report its state")
	}
	if len(fanart.Capabilities) != 1 || fanart.Capabilities[0] != provider.CapArtwork {
		t.Fatalf("fanart capabilities = %v, want [artwork]", fanart.Capabilities)
	}
	if fanart.Source == "" {
		t.Fatal("fanart source is empty, want the registration source")
	}
	// A disabled provider is not usable, so it must explain why even though its own
	// health report is clean.
	if !strings.Contains(fanart.Health.Reason, "disabled") {
		t.Fatalf("fanart health reason = %q, want it to explain that the provider is disabled", fanart.Health.Reason)
	}

	// A provider that is not usable must carry the reason it reported.
	simkl := body.Providers[0]
	if simkl.Health.State != provider.HealthAuthFailed {
		t.Fatalf("simkl health state = %q, want auth_failed", simkl.Health.State)
	}
	if simkl.Health.Reason != "SIMKL_CLIENT_ID is not configured" {
		t.Fatalf("simkl health reason = %q, want the provider-reported reason", simkl.Health.Reason)
	}
	// A healthy provider has nothing to explain, and must not invent a reason.
	if tmdb := body.Providers[1]; tmdb.Health.Reason != "" {
		t.Fatalf("tmdb health reason = %q, want empty for a healthy provider", tmdb.Health.Reason)
	}
}

// TestListProvidersUnusableWithoutReasonStillExplainsItself pins the "never a
// bare state" rule for providers that report no reason of their own.
func TestListProvidersUnusableWithoutReasonStillExplainsItself(t *testing.T) {
	_, database := newProviderTestDB(t)
	registry := provider.NewRegistry(db.NewProviderSettingsStore(database))
	if err := registry.Register(&fakeProvider{
		identity:     provider.Identity{ID: "silent", Name: "Silent", Version: "1", Kind: provider.KindLLM},
		capabilities: []provider.Capability{provider.CapChat},
		health:       provider.Health{State: provider.HealthCoolingDown},
	}); err != nil {
		t.Fatalf("register silent: %v", err)
	}
	router := newProviderRouter(t, database, registry)

	body := decode[providerListResponse](t, do(t, router, http.MethodGet, "/api/v1/providers"))
	if len(body.Providers) != 1 {
		t.Fatalf("provider count = %d, want 1", len(body.Providers))
	}
	got := body.Providers[0]
	if got.Health.State != provider.HealthCoolingDown {
		t.Fatalf("health state = %q, want cooling_down", got.Health.State)
	}
	if strings.TrimSpace(got.Health.Reason) == "" {
		t.Fatalf("health reason is empty for an unusable provider (state %q): a client must be able to act on it", got.Health.State)
	}
	if !strings.Contains(got.Health.Reason, "cooling") {
		t.Fatalf("health reason = %q, want it to restate the cooling_down state", got.Health.Reason)
	}
}

// TestListProvidersEmptyIsAnArrayNotNil keeps the envelope stable for clients:
// no providers is [], never null.
func TestListProvidersEmptyIsAnArrayNotNil(t *testing.T) {
	_, database := newProviderTestDB(t)
	registry := provider.NewRegistry(db.NewProviderSettingsStore(database))
	router := newProviderRouter(t, database, registry)

	rec := do(t, router, http.MethodGet, "/api/v1/providers")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"providers":[]}` {
		t.Fatalf("body = %s, want {\"providers\":[]}", got)
	}
}

func TestGetProviderReturnsOneProvider(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	rec := do(t, router, http.MethodGet, "/api/v1/providers/tmdb")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	got := decode[v1.ProviderInfo](t, rec)
	if got.ID != "tmdb" || got.Name != "TMDB" || got.Kind != provider.KindMetadata {
		t.Fatalf("provider = %+v, want the tmdb identity", got)
	}
	if !got.Enabled {
		t.Fatal("tmdb enabled = false, want true")
	}
	if got.Priority != 10 {
		t.Fatalf("tmdb priority = %d, want 10", got.Priority)
	}
	if len(got.Capabilities) != 2 {
		t.Fatalf("tmdb capabilities = %v, want search and details", got.Capabilities)
	}
}

func TestGetUnknownProviderReturns404(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	rec := do(t, router, http.MethodGet, "/api/v1/providers/does-not-exist")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "provider_registry") || strings.Contains(rec.Body.String(), "sql") {
		t.Fatalf("404 body leaks internals: %s", rec.Body.String())
	}
}

// TestPatchTogglesEnabledAndChangesPriority covers the read-back requirement: the
// PATCH response and a subsequent GET must both show the new values.
func TestPatchTogglesEnabledAndChangesPriority(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	rec := doJSON(t, router, http.MethodPatch, "/api/v1/providers/tmdb", `{"enabled":false,"priority":3}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	patched := decode[v1.ProviderInfo](t, rec)
	if patched.Enabled {
		t.Fatal("PATCH response enabled = true, want false")
	}
	if patched.Priority != 3 {
		t.Fatalf("PATCH response priority = %d, want 3", patched.Priority)
	}

	// The change must be observable through a separate request.
	got := decode[v1.ProviderInfo](t, do(t, router, http.MethodGet, "/api/v1/providers/tmdb"))
	if got.Enabled {
		t.Fatal("GET after PATCH: enabled = true, want false")
	}
	if got.Priority != 3 {
		t.Fatalf("GET after PATCH: priority = %d, want 3", got.Priority)
	}

	// Re-enabling works too, and must not clear the priority it did not send.
	reenabled := decode[v1.ProviderInfo](t, doJSON(t, router, http.MethodPatch, "/api/v1/providers/tmdb", `{"enabled":true}`))
	if !reenabled.Enabled {
		t.Fatal("PATCH enabled=true: enabled = false, want true")
	}
	if reenabled.Priority != 3 {
		t.Fatalf("PATCH enabled=true: priority = %d, want 3 (unchanged)", reenabled.Priority)
	}
}

func TestPatchUnknownProviderReturns404(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	rec := doJSON(t, router, http.MethodPatch, "/api/v1/providers/nope", `{"enabled":false}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", rec.Code, rec.Body.String())
	}
}

// TestPatchEmptyBodyReturns400 covers both ways of saying nothing.
func TestPatchEmptyBodyReturns400(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	for _, body := range []string{"", "{}", `{"unrelated":"field"}`} {
		rec := doJSON(t, router, http.MethodPatch, "/api/v1/providers/tmdb", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PATCH with body %q: status = %d, want 400 (body %s)", body, rec.Code, rec.Body.String())
		}
	}

	// A rejected request must not have changed anything.
	got := decode[v1.ProviderInfo](t, do(t, router, http.MethodGet, "/api/v1/providers/tmdb"))
	if !got.Enabled || got.Priority != 10 {
		t.Fatalf("provider after rejected PATCHes = %+v, want enabled=true priority=10", got)
	}
}

// TestPatchPersistsAcrossRestart is the restart-survival proof at the HTTP level.
//
// The first act writes through store instance #1 and closes the database. The
// second act reopens the same file with a NEW ProviderSettingsStore, builds a
// fresh registry whose defaults are the original configuration, calls Load, and
// reads the choice back through a new router. Nothing survives in Go memory, so
// the only way the answer can come back correct is from disk.
func TestPatchPersistsAcrossRestart(t *testing.T) {
	path, first := newProviderTestDB(t)
	firstRouter := newProviderRouter(t, first, newTestRegistry(t, first))

	// Toggle enabled on a provider registered at priority 20, and set an explicit
	// priority on a provider registered at priority 10.
	if rec := doJSON(t, firstRouter, http.MethodPatch, "/api/v1/providers/fanart", `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH fanart status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, firstRouter, http.MethodPatch, "/api/v1/providers/tmdb", `{"enabled":false,"priority":1}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH tmdb status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first database: %v", err)
	}

	// Restart: a new store instance over the same file, a new registry with the
	// original registered defaults, then Load - exactly what main.go does on boot.
	second, err := db.Open(path)
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	defer second.Close()
	restarted := provider.NewRegistry(db.NewProviderSettingsStore(second))
	registerTestProviders(t, restarted)
	if err := restarted.Load(context.Background()); err != nil {
		t.Fatalf("registry.Load after restart: %v", err)
	}
	secondRouter := newProviderRouter(t, second, restarted)

	tmdb := decode[v1.ProviderInfo](t, do(t, secondRouter, http.MethodGet, "/api/v1/providers/tmdb"))
	if tmdb.Enabled {
		t.Fatal("tmdb enabled after restart = true, want false (the toggle did not persist)")
	}
	if tmdb.Priority != 1 {
		t.Fatalf("tmdb priority after restart = %d, want 1 (the override did not persist)", tmdb.Priority)
	}

	// fanart only ever had enabled overridden, so its configured priority must
	// come back from the registration defaults, not from a fabricated stored 0.
	fanart := decode[v1.ProviderInfo](t, do(t, secondRouter, http.MethodGet, "/api/v1/providers/fanart"))
	if !fanart.Enabled {
		t.Fatal("fanart enabled after restart = false, want true (the re-enable did not persist)")
	}
	if fanart.Priority != 20 {
		t.Fatalf("fanart priority after restart = %d, want 20 (the configured default must survive a partial override)", fanart.Priority)
	}
}

// TestHealthShapeUnchanged is the backward-compatibility guard for the existing
// health route: the provider endpoints are additive, so /health must answer
// exactly as it did before.
func TestHealthShapeUnchanged(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	rec := do(t, router, http.MethodGet, "/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("/health status = %d, want 200", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /health: %v", err)
	}
	if len(health) != 1 || health["status"] != "ok" {
		t.Fatalf("/health body = %v, want exactly {\"status\":\"ok\"}", health)
	}
}

// TestProviderStatesShapeUnchanged pins the existing provider-state monitoring
// response. A row is seeded because the existing handler renders an empty table
// as JSON null; pinning that quirk would be pinning a bug, so the populated shape
// is what is asserted here.
func TestProviderStatesShapeUnchanged(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	if _, err := database.Exec(
		`INSERT INTO provider_state (provider_name, state, cooldown_until, created_at, updated_at)
		 VALUES ('tmdb', 'healthy', '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed provider_state: %v", err)
	}

	rec := do(t, router, http.MethodGet, "/api/v1/provider-states")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/v1/provider-states status = %d, want 200", rec.Code)
	}
	var states []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &states); err != nil {
		t.Fatalf("decode /api/v1/provider-states: %v (body %s)", err, rec.Body.String())
	}
	if len(states) != 1 {
		t.Fatalf("/api/v1/provider-states returned %d entries, want 1", len(states))
	}
	for _, key := range []string{
		"provider_name", "state", "cooldown_until", "consecutive_failures", "retry_count",
	} {
		if _, ok := states[0][key]; !ok {
			t.Fatalf("/api/v1/provider-states entry is missing key %q (entry %v)", key, states[0])
		}
	}
}

// TestStatsShapeUnchanged pins the documented catalogue counters, which share the
// v1 group with the new provider routes.
func TestStatsShapeUnchanged(t *testing.T) {
	_, database := newProviderTestDB(t)
	router := newProviderRouter(t, database, newTestRegistry(t, database))

	rec := do(t, router, http.MethodGet, "/api/v1/stats")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/v1/stats status = %d, want 200", rec.Code)
	}
	var stats map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode /api/v1/stats: %v", err)
	}
	for _, key := range []string{
		"movie_count", "version_count", "complete_movies", "incomplete_movies",
		"complete_versions", "incomplete_versions", "missing_covers",
		"missing_posters", "api_keys_configured",
	} {
		if _, ok := stats[key]; !ok {
			t.Fatalf("/api/v1/stats is missing key %q (body %v)", key, stats)
		}
	}
}

// TestProviderRoutesAreWiredInMain checks the mirror above against the real route
// table, so a route added to the test harness but forgotten in production (or the
// reverse) fails here instead of in a live sweep.
func TestProviderRoutesAreWiredInMain(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "cmd", "api-gin", "main.go"))
	if err != nil {
		t.Fatalf("read cmd/api-gin/main.go: %v", err)
	}
	mainGo := string(source)
	for _, want := range []string{
		`GET("/providers", providerAPI.List)`,
		`GET("/providers/:id", providerAPI.Get)`,
		`PATCH("/providers/:id", providerAPI.Patch)`,
		`provider.NewRegistry(db.NewProviderSettingsStore(database))`,
		`registry.Load(`,
	} {
		if !strings.Contains(mainGo, want) {
			t.Fatalf("cmd/api-gin/main.go does not contain %q: the provider routes or the settings store are not wired", want)
		}
	}
}
