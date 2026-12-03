package providers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"llm-catalog/internal/config"
	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fullTestConfig is a configuration in which every provider has usable credentials, so a
// test can assert enablement without also asserting credential handling.
func fullTestConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		TMDB: config.TMDB{
			APIKey:       "tmdb-key",
			ImageBaseURL: "https://image.tmdb.org/t/p",
		},
		OMDB:      config.OMDB{APIKeys: []string{"omdb-key"}},
		Trakt:     config.Trakt{ClientID: "trakt-id"},
		Watchmode: config.Watchmode{APIKey: "watchmode-key"},
		Simkl:     config.Simkl{ClientID: "simkl-id"},
		FanartTV:  config.FanartTV{APIKey: "fanart-key"},
		LLM:       config.LLM{ConfigPath: writeLLMConfig(t)},
	}
}

// writeLLMConfig writes a minimal, valid llm.yaml and returns its path, so the llm
// provider's configuration diagnosis runs against a real file instead of a stub.
func writeLLMConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "llm.yaml")
	body := `providers:
  - name: "test-openai"
    type: "openai"
    base_url: "http://127.0.0.1:1"
    model: "test-model"
    enabled: true
execution:
  timeout_seconds: 1
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing the test llm config: %v", err)
	}
	return path
}

// viewsByID indexes a registry listing for assertions that name providers by id.
func viewsByID(t *testing.T, reg *provider.Registry) map[string]provider.View {
	t.Helper()
	byID := make(map[string]provider.View)
	for _, view := range reg.List(context.Background()) {
		byID[view.ID] = view
	}
	return byID
}

func TestDefaultRegistryRejectsNilConfig(t *testing.T) {
	if _, err := DefaultRegistry(nil, nil); err == nil {
		t.Fatal("expected an error for a nil configuration, got nil")
	}
}

func TestDefaultRegistryRegistersAllSevenWithDefaultPriorities(t *testing.T) {
	reg, err := DefaultRegistry(fullTestConfig(t), nil, WithLLMChatExecutor(&fakeChatExecutor{}))
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	if reg.Len() != 7 {
		t.Fatalf("expected 7 providers, got %d", reg.Len())
	}

	want := map[string]int{
		ProviderTMDB:      PriorityTMDB,
		ProviderOMDB:      PriorityOMDB,
		ProviderTrakt:     PriorityTrakt,
		ProviderWatchmode: PriorityWatchmode,
		ProviderSimkl:     PrioritySimkl,
		ProviderFanart:    PriorityFanart,
		ProviderLLM:       PriorityLLM,
	}
	views := viewsByID(t, reg)
	for id, priority := range want {
		view, ok := views[id]
		if !ok {
			t.Fatalf("provider %q was not registered", id)
		}
		if view.Priority != priority {
			t.Errorf("provider %q has priority %d, want %d", id, view.Priority, priority)
		}
		if view.Source != provider.SourceBuiltin {
			t.Errorf("provider %q is marked as %q, want builtin", id, view.Source)
		}
	}
}

// TestDefaultRegistryCallOrderFollowsPriority proves the ordering a scan actually depends
// on: lower priority runs first, so TMDB is asked before OMDb and artwork is asked of TMDB
// before Fanart.tv.
func TestDefaultRegistryCallOrderFollowsPriority(t *testing.T) {
	reg, err := DefaultRegistry(fullTestConfig(t), nil, WithLLMChatExecutor(&fakeChatExecutor{}))
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}

	tests := []struct {
		capability provider.Capability
		wantIDs    []string
	}{
		{provider.CapSearch, []string{ProviderTMDB, ProviderOMDB}},
		{provider.CapDetails, []string{ProviderTMDB, ProviderOMDB}},
		{provider.CapArtwork, []string{ProviderTMDB, ProviderFanart}},
		// simkl is deliberately absent: it is registered disabled.
		{provider.CapAvailability, []string{ProviderTrakt, ProviderWatchmode}},
		{provider.CapChat, []string{ProviderLLM}},
	}

	for _, test := range tests {
		t.Run(string(test.capability), func(t *testing.T) {
			got := reg.ByCapability(test.capability)
			if len(got) != len(test.wantIDs) {
				t.Fatalf("expected %d providers for %q, got %d", len(test.wantIDs), test.capability, len(got))
			}
			for i, wantID := range test.wantIDs {
				if id := got[i].Identity().ID; id != wantID {
					t.Errorf("position %d: expected %q, got %q", i, wantID, id)
				}
			}
		})
	}
}

// TestDefaultRegistryRegistersSimklDisabledWithAnActionableReason is the operator-facing
// contract for the one provider whose known failure is a configuration mistake.
func TestDefaultRegistryRegistersSimklDisabledWithAnActionableReason(t *testing.T) {
	reg, err := DefaultRegistry(fullTestConfig(t), nil)
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}

	view, ok := reg.Get(context.Background(), ProviderSimkl)
	if !ok {
		t.Fatal("simkl was not registered at all; a missing provider is not the same as a disabled one")
	}
	if view.Enabled {
		t.Fatal("simkl must be registered disabled: a client id that is really the Trakt one only fails at scan time")
	}
	if view.Health.State != provider.HealthDisabled {
		t.Fatalf("expected disabled health, got %+v", view.Health)
	}
	for _, want := range []string{"client_id", "Trakt", "412", "simkl.com/oauth"} {
		if !strings.Contains(view.Health.Reason, want) {
			t.Errorf("the health reason must mention %q: %q", want, view.Health.Reason)
		}
	}
}

// TestDefaultRegistryDisablesProvidersWithoutCredentials pins the behaviour that keeps a
// missing key from looking like a working provider that silently returns nothing.
func TestDefaultRegistryDisablesProvidersWithoutCredentials(t *testing.T) {
	// Only TMDB is configured; everything else has no credential.
	cfg := &config.Config{
		TMDB: config.TMDB{APIReadAccessToken: "tmdb-token"},
	}
	reg, err := DefaultRegistry(cfg, nil)
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}

	views := viewsByID(t, reg)
	if !views[ProviderTMDB].Enabled {
		t.Error("tmdb has a read access token and must be enabled")
	}

	wantReasons := map[string]string{
		ProviderOMDB:      "omdb.api_keys",
		ProviderTrakt:     "trakt.client_id",
		ProviderWatchmode: "watchmode.api_key",
		ProviderFanart:    "fanart_tv.api_key",
	}
	for id, marker := range wantReasons {
		view := views[id]
		if view.Enabled {
			t.Errorf("provider %q has no credential and must be disabled", id)
			continue
		}
		if view.Health.State != provider.HealthDisabled || !strings.Contains(view.Health.Reason, marker) {
			t.Errorf("provider %q must explain which setting to fill (%q): %+v", id, marker, view.Health)
		}
	}
}

func TestDefaultRegistryEnablesConfiguredProviders(t *testing.T) {
	reg, err := DefaultRegistry(fullTestConfig(t), nil, WithLLMChatExecutor(&fakeChatExecutor{}))
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	views := viewsByID(t, reg)
	for _, id := range []string{ProviderTMDB, ProviderOMDB, ProviderTrakt, ProviderWatchmode, ProviderFanart, ProviderLLM} {
		if !views[id].Enabled {
			t.Errorf("provider %q is fully configured and must be enabled: %+v", id, views[id])
		}
	}
	if views[ProviderSimkl].Enabled {
		t.Error("simkl must stay disabled even with a client id configured")
	}
}

// TestDefaultRegistryLLMWithoutExecutorExplainsItself covers the case where the caller
// cannot build the LLM chain (it needs the SQLite provider-state store): the provider is
// still registered, switched off, and says exactly what to pass.
func TestDefaultRegistryLLMWithoutExecutorExplainsItself(t *testing.T) {
	tests := []struct {
		name      string
		configLLM config.LLM
		want      string
	}{
		{
			name:      "no config path",
			configLLM: config.LLM{},
			want:      "llm.config_path is empty",
		},
		{
			name:      "config path that does not exist",
			configLLM: config.LLM{ConfigPath: filepath.Join(t.TempDir(), "missing.yaml")},
			want:      "could not be loaded",
		},
		{
			name:      "valid config without an executor",
			configLLM: config.LLM{ConfigPath: writeLLMConfig(t)},
			want:      "WithLLMChatExecutor",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := fullTestConfig(t)
			cfg.LLM = test.configLLM

			reg, err := DefaultRegistry(cfg, nil)
			if err != nil {
				t.Fatalf("DefaultRegistry: %v", err)
			}
			view, ok := reg.Get(context.Background(), ProviderLLM)
			if !ok {
				t.Fatal("the llm provider must be registered even when it cannot be used")
			}
			if view.Enabled {
				t.Fatal("the llm provider was not given an executor and must be disabled")
			}
			if view.Health.State != provider.HealthDisabled || !strings.Contains(view.Health.Reason, test.want) {
				t.Fatalf("expected a reason mentioning %q, got %+v", test.want, view.Health)
			}
		})
	}
}

func TestDefaultRegistryLLMWithExecutorIsUsable(t *testing.T) {
	executor := &fakeChatExecutor{chat: func(context.Context, string) (string, error) {
		return "The Matrix (1999)", nil
	}}
	reg, err := DefaultRegistry(fullTestConfig(t), nil, WithLLMChatExecutor(executor))
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}

	chatters := reg.ByCapability(provider.CapChat)
	if len(chatters) != 1 {
		t.Fatalf("expected one usable chat provider, got %d", len(chatters))
	}
	answer, err := chatters[0].(provider.Chatter).Chat(context.Background(), "matrix.1999.mkv")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if answer != "The Matrix (1999)" {
		t.Fatalf("unexpected answer: %q", answer)
	}
}

// TestDefaultRegistryPassesHealthThrough proves the health function a caller supplies is
// the one reported, keyed by provider id — and that a provider nobody reported on stays
// unknown rather than being assumed healthy.
func TestDefaultRegistryPassesHealthThrough(t *testing.T) {
	healthFn := func(_ context.Context, providerID string) provider.Health {
		switch providerID {
		case ProviderTMDB:
			return provider.Health{State: provider.HealthHealthy}
		case ProviderOMDB:
			return provider.Health{State: provider.HealthAuthFailed, Reason: "omdb rejected every key"}
		}
		return provider.Health{State: provider.HealthUnknown}
	}

	reg, err := DefaultRegistry(fullTestConfig(t), healthFn, WithLLMChatExecutor(&fakeChatExecutor{}))
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}

	views := viewsByID(t, reg)
	if got := views[ProviderTMDB].Health.State; got != provider.HealthHealthy {
		t.Errorf("tmdb health = %q, want healthy", got)
	}
	if got := views[ProviderOMDB].Health; got.State != provider.HealthAuthFailed || got.Reason != "omdb rejected every key" {
		t.Errorf("omdb health = %+v, want the reported auth failure with its reason", got)
	}
	if got := views[ProviderFanart].Health.State; got != provider.HealthUnknown {
		t.Errorf("fanart was not reported on and must stay unknown, got %q", got)
	}
}

func TestHealthFrom(t *testing.T) {
	tests := []struct {
		name    string
		probe   healthFunc
		dormant string
		want    provider.HealthState
	}{
		{
			name: "nothing observed and nothing dormant is unknown",
			want: provider.HealthUnknown,
		},
		{
			name:    "dormant with no observation reports the reason",
			dormant: "registered disabled: no key",
			want:    provider.HealthDisabled,
		},
		{
			name: "a live observation wins",
			probe: func(context.Context) provider.Health {
				return provider.Health{State: provider.HealthHealthy}
			},
			dormant: "registered disabled: no key",
			want:    provider.HealthHealthy,
		},
		{
			name: "a probe that knows nothing defers to the dormant reason",
			probe: func(context.Context) provider.Health {
				return provider.Health{State: provider.HealthUnknown}
			},
			dormant: "registered disabled: no key",
			want:    provider.HealthDisabled,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := healthFrom(context.Background(), test.probe, test.dormant)
			if got.State != test.want {
				t.Fatalf("state = %q, want %q (%+v)", got.State, test.want, got)
			}
			if got.State == provider.HealthDisabled && got.Reason == "" {
				t.Error("a disabled provider must always carry a reason")
			}
		})
	}
}

func TestNormaliseHealthFillsAMissingReason(t *testing.T) {
	got := normaliseHealth(provider.Health{State: provider.HealthCoolingDown})
	if got.State != provider.HealthCoolingDown {
		t.Fatalf("state = %q, want cooling_down", got.State)
	}
	if !strings.Contains(got.Reason, "without saying why") {
		t.Fatalf("expected a reason stating the cause is unknown, got %q", got.Reason)
	}
}

func TestIsNoMatch(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errText("not found: omdb: Movie not found!"), true},
		{errText("not found: omdb: Incorrect IMDb ID."), true},
		{errText("omdb: Invalid API key!"), false},
		{errText("tmdb search status 401: Invalid API key"), false},
		{errText("dial tcp 127.0.0.1:443: connect: connection refused"), false},
	}
	for _, test := range tests {
		if got := isNoMatch(test.err); got != test.want {
			t.Errorf("isNoMatch(%v) = %v, want %v", test.err, got, test.want)
		}
	}
}

func TestHasHTTPStatus(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code int
		want bool
	}{
		{"nil error", nil, 404, false},
		{"tmdb details status", errText("tmdb details status 404: gone"), 404, true},
		{"fanart status", errText("fanart status 404"), 404, true},
		{"simkl wrapped status", errText("simkl rejected the credential: simkl status 412"), 412, true},
		{"a different status", errText("trakt status 401"), 404, false},
		{"no status at all", errText("dial tcp: timeout"), 404, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := hasHTTPStatus(test.err, test.code); got != test.want {
				t.Fatalf("hasHTTPStatus(%v, %d) = %v, want %v", test.err, test.code, got, test.want)
			}
		})
	}
}

func TestYearFromText(t *testing.T) {
	tests := []struct {
		in   string
		want int
	}{
		{"1999", 1999},
		{"1999-03-30", 1999},
		{"1999–2007", 1999},
		{"", 0},
		{"unknown", 0},
		{"12", 0},
		{"  2008  ", 2008},
	}
	for _, test := range tests {
		if got := yearFromText(test.in); got != test.want {
			t.Errorf("yearFromText(%q) = %d, want %d", test.in, got, test.want)
		}
	}
}

func TestParseFloat(t *testing.T) {
	tests := []struct {
		in   string
		want float64
	}{
		{"8.7", 8.7},
		{"", 0},
		{"N/A", 0},
		{"n/a", 0},
		{"not-a-number", 0},
	}
	for _, test := range tests {
		if got := parseFloat(test.in); got != test.want {
			t.Errorf("parseFloat(%q) = %v, want %v", test.in, got, test.want)
		}
	}
}

func TestRecordFromMovie(t *testing.T) {
	if got := recordFromMovie(nil); got != nil {
		t.Fatalf("a nil movie must yield no record, got %+v", got)
	}

	// ScoreIMDB wins over the formatted rating string when both exist.
	record := recordFromMovie(&metadata.Movie{
		CanonicalTitle: "The Matrix",
		OriginalTitle:  "The Matrix",
		Year:           1999,
		Runtime:        136,
		Plot:           "A hacker learns the truth.",
		Genres:         []string{"Action"},
		TMDBID:         603,
		IMDBID:         "tt0133093",
		PosterPath:     "https://example.test/poster.jpg",
		BackdropPath:   "https://example.test/backdrop.jpg",
		ScoreIMDB:      8.7,
		Rating:         "7.0",
	})
	if record.Rating != 8.7 {
		t.Errorf("expected the explicit imdb score, got %v", record.Rating)
	}
	if record.Title != "The Matrix" || record.Year != 1999 || record.Runtime != 136 {
		t.Errorf("core fields were not mapped: %+v", record)
	}
	if record.TMDBID != 603 || record.IMDbID != "tt0133093" {
		t.Errorf("identifiers were not mapped: %+v", record)
	}
	if record.BackdropURL != "https://example.test/backdrop.jpg" {
		t.Errorf("artwork urls were not mapped: %+v", record)
	}

	// With no explicit score the formatted rating is read, so a client that only fills
	// Rating still produces a usable number.
	fallback := recordFromMovie(&metadata.Movie{CanonicalTitle: "Heat", Rating: "8.3"})
	if fallback.Rating != 8.3 {
		t.Errorf("expected the rating string to be parsed, got %v", fallback.Rating)
	}
}

// errText is a tiny error helper so the classification tables stay readable.
func errText(message string) error { return &textError{message: message} }

type textError struct{ message string }

func (e *textError) Error() string { return e.message }
