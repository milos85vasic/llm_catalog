package llm

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"llm-catalog/internal/db"
)

// ---------------------------------------------------------------------------
// fixtures / helpers
// ---------------------------------------------------------------------------

const testPrompt = "The.Matrix.1999.1080p.BluRay.x264-GROUP.mkv"

func ptr(v int) *int { return &v }

// testEnv owns a real SQLite database plus the real ProviderStateManager.
type testEnv struct {
	psm  *db.ProviderStateManager
	path string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.db")
	database, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(database); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	psm := db.NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		t.Fatalf("EnsureTables: %v", err)
	}
	return &testEnv{psm: psm, path: path}
}

// state reads the persisted provider state.
func (e *testEnv) state(t *testing.T, name string) *db.ProviderState {
	t.Helper()
	ps, err := e.psm.GetProviderState(name)
	if err != nil {
		t.Fatalf("GetProviderState(%q): %v", name, err)
	}
	return ps
}

// setState forces a provider row into a given state before a call.
func (e *testEnv) setState(t *testing.T, name, state string, cooldownUntil time.Time, consecutiveFailures int) {
	t.Helper()
	ps := e.state(t, name)
	ps.State = state
	ps.CooldownUntil = cooldownUntil.UTC()
	ps.ConsecutiveFailures = consecutiveFailures
	if err := e.psm.UpdateProviderState(ps); err != nil {
		t.Fatalf("UpdateProviderState(%q): %v", name, err)
	}
}

// queryInt runs a scalar read on a second handle against the same SQLite file
// so tests assert on real persisted column values, not on struct copies.
func (e *testEnv) queryInt(t *testing.T, query string, args ...any) int {
	t.Helper()
	handle, err := sql.Open("sqlite", e.path)
	if err != nil {
		t.Fatalf("open read handle: %v", err)
	}
	defer handle.Close()
	var v int
	if err := handle.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return v
}

// stubProvider is a real httptest server that records every request it receives.
type stubProvider struct {
	srv *httptest.Server

	mu      sync.Mutex
	bodies  []string
	paths   []string
	headers []http.Header
}

// stubResponse returns (status, body) for the 1-based call number.
type stubResponse func(call int, body string) (int, string)

func newStubProvider(t *testing.T, respond stubResponse) *stubProvider {
	t.Helper()
	if respond == nil {
		respond = func(int, string) (int, string) { return http.StatusOK, `{}` }
	}
	sp := &stubProvider{}
	sp.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sp.mu.Lock()
		sp.bodies = append(sp.bodies, string(body))
		sp.paths = append(sp.paths, r.URL.Path)
		sp.headers = append(sp.headers, r.Header.Clone())
		call := len(sp.bodies)
		sp.mu.Unlock()

		status, respBody := respond(call, string(body))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(sp.srv.Close)
	return sp
}

func (sp *stubProvider) url() string { return sp.srv.URL }

func (sp *stubProvider) calls() int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return len(sp.bodies)
}

func (sp *stubProvider) body(i int) string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if i >= len(sp.bodies) {
		return ""
	}
	return sp.bodies[i]
}

func (sp *stubProvider) path(i int) string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if i >= len(sp.paths) {
		return ""
	}
	return sp.paths[i]
}

func (sp *stubProvider) header(i int) http.Header {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if i >= len(sp.headers) {
		return http.Header{}
	}
	return sp.headers[i]
}

func identJSON(title string, year int, confidence float64) string {
	return fmt.Sprintf(`{"title":%q,"year":%d,"confidence":%v,"reasoning":"reasoned from filename"}`,
		title, year, confidence)
}

func fenced(s string) string { return "```json\n" + s + "\n```" }

func openAIBody(content string) string {
	return fmt.Sprintf(`{"choices":[{"message":{"content":%q}}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}`, content)
}

func anthropicBody(content string) string {
	return fmt.Sprintf(`{"content":[{"text":%q}],"usage":{"prompt_tokens":50,"completion_tokens":10,"total_tokens":60}}`, content)
}

func ollamaBody(content string) string { return fmt.Sprintf(`{"response":%q}`, content) }

func providerConfig(name, typ, baseURL string, quality int) ProviderConfig {
	return ProviderConfig{
		Name:         name,
		Type:         typ,
		BaseURL:      baseURL,
		APIKey:       "test-" + name + "-key",
		Model:        "test-model-" + name,
		MaxTokens:    512,
		Temperature:  0.1,
		QualityScore: quality,
		Enabled:      true,
	}
}

// newTestClient builds a real Client. MaxRetries defaults to 0 so the retry
// backoff cannot slow the suite down; tests that need retries opt in.
func newTestClient(t *testing.T, env *testEnv, exec ExecutionConfig, providers ...ProviderConfig) *Client {
	t.Helper()
	if exec.TimeoutSeconds == nil {
		exec.TimeoutSeconds = ptr(5)
	}
	if exec.MaxRetries == nil {
		exec.MaxRetries = ptr(0)
	}
	cfg := &LLMConfig{Providers: providers, Execution: exec}
	if err := cfg.validate(); err != nil {
		t.Fatalf("cfg.validate(): %v", err)
	}
	return NewClient(cfg, env.psm)
}

// ---------------------------------------------------------------------------
// provider ordering
// ---------------------------------------------------------------------------

func TestEnabledProviders_SortsByQualityDescAndDropsDisabled(t *testing.T) {
	cfg := &LLMConfig{
		Providers: []ProviderConfig{
			{Name: "low", QualityScore: 10, Enabled: true},
			{Name: "top", QualityScore: 90, Enabled: true},
			{Name: "disabled-best", QualityScore: 99, Enabled: false},
			{Name: "mid", QualityScore: 50, Enabled: true},
			{Name: "disabled-worst", QualityScore: 1, Enabled: false},
			{Name: "tie-a", QualityScore: 50, Enabled: true},
		},
	}

	got := cfg.EnabledProviders()
	if len(got) != 4 {
		t.Fatalf("expected 4 enabled providers, got %d (%v)", len(got), names(got))
	}
	if got[0].Name != "top" {
		t.Fatalf("expected highest quality first, got %q", got[0].Name)
	}
	for i := 1; i < len(got); i++ {
		if got[i].QualityScore > got[i-1].QualityScore {
			t.Fatalf("providers not sorted descending: %v", names(got))
		}
	}
	for _, p := range got {
		if !p.Enabled {
			t.Fatalf("disabled provider %q leaked into enabled list", p.Name)
		}
		if strings.HasPrefix(p.Name, "disabled-") {
			t.Fatalf("disabled provider %q leaked into enabled list", p.Name)
		}
	}
	// The full provider list (including disabled) must be untouched.
	if len(cfg.Providers) != 6 {
		t.Fatalf("EnabledProviders mutated cfg.Providers: len=%d", len(cfg.Providers))
	}
}

func names(ps []ProviderConfig) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, fmt.Sprintf("%s=%d", p.Name, p.QualityScore))
	}
	return out
}

// ---------------------------------------------------------------------------
// happy path across all four provider types
// ---------------------------------------------------------------------------

func TestIdentifyMovie_ProviderTypes(t *testing.T) {
	content := fenced(identJSON("The Matrix", 1999, 0.97))

	cases := []struct {
		name        string
		typ         string
		wantPath    string
		wantBody    string
		body        string
		headerCheck func(t *testing.T, h http.Header, key string)
	}{
		{
			name:     "deepseek",
			typ:      "deepseek",
			wantPath: "/chat/completions",
			wantBody: `"model":"test-model-deepseek"`,
			body:     openAIBody(content),
			headerCheck: func(t *testing.T, h http.Header, key string) {
				if got := h.Get("Authorization"); got != "Bearer "+key {
					t.Fatalf("Authorization header = %q, want %q", got, "Bearer "+key)
				}
			},
		},
		{
			name:     "openai",
			typ:      "openai",
			wantPath: "/chat/completions",
			wantBody: `"model":"test-model-openai"`,
			body:     openAIBody(content),
			headerCheck: func(t *testing.T, h http.Header, key string) {
				if got := h.Get("Authorization"); got != "Bearer "+key {
					t.Fatalf("Authorization header = %q, want %q", got, "Bearer "+key)
				}
			},
		},
		{
			name:     "anthropic",
			typ:      "anthropic",
			wantPath: "/v1/messages",
			wantBody: `"system":"You are a movie identification assistant`,
			body:     anthropicBody(content),
			headerCheck: func(t *testing.T, h http.Header, key string) {
				if got := h.Get("x-api-key"); got != key {
					t.Fatalf("x-api-key header = %q, want %q", got, key)
				}
				if got := h.Get("anthropic-version"); got != "2023-06-01" {
					t.Fatalf("anthropic-version header = %q", got)
				}
			},
		},
		{
			name:     "ollama",
			typ:      "ollama",
			wantPath: "/api/generate",
			wantBody: `"format":"json"`,
			body:     ollamaBody(content),
			headerCheck: func(t *testing.T, h http.Header, key string) {
				if got := h.Get("Authorization"); got != "Bearer "+key {
					t.Fatalf("Authorization header = %q, want %q", got, "Bearer "+key)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			stub := newStubProvider(t, func(int, string) (int, string) {
				return http.StatusOK, tc.body
			})
			p := providerConfig(tc.name, tc.typ, stub.url(), 80)
			client := newTestClient(t, env, ExecutionConfig{}, p)

			result, err := client.IdentifyMovie(testPrompt)
			if err != nil {
				t.Fatalf("IdentifyMovie: %v", err)
			}
			if result == nil {
				t.Fatal("IdentifyMovie returned nil result with nil error")
			}
			if result.Title != "The Matrix" || result.Year != 1999 {
				t.Fatalf("unexpected result: %+v", result)
			}
			if result.Confidence != 0.97 {
				t.Fatalf("confidence = %v, want 0.97", result.Confidence)
			}
			if result.Reasoning == "" {
				t.Fatal("reasoning was not propagated")
			}

			if got := stub.calls(); got != 1 {
				t.Fatalf("server saw %d calls, want 1", got)
			}
			if got := stub.path(0); got != tc.wantPath {
				t.Fatalf("request path = %q, want %q", got, tc.wantPath)
			}
			if got := stub.body(0); !strings.Contains(got, tc.wantBody) {
				t.Fatalf("request body missing %q: %s", tc.wantBody, got)
			}
			if got := stub.body(0); !strings.Contains(got, testPrompt) {
				t.Fatalf("prompt not forwarded to provider: %s", got)
			}
			tc.headerCheck(t, stub.header(0), providerKey(tc.name))
		})
	}
}

// providerKey mirrors the API key providerConfig assigns to a provider name.
func providerKey(name string) string { return "test-" + name + "-key" }

// ---------------------------------------------------------------------------
// token accounting
// ---------------------------------------------------------------------------

func TestIdentifyMovie_TokenAccountingPersisted(t *testing.T) {
	env := newTestEnv(t)
	stub := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusOK, openAIBody(fenced(identJSON("The Matrix", 1999, 0.97)))
	})
	p := providerConfig("deepseek", "deepseek", stub.url(), 90)
	client := newTestClient(t, env, ExecutionConfig{}, p)

	if _, err := client.IdentifyMovie(testPrompt); err != nil {
		t.Fatalf("first IdentifyMovie: %v", err)
	}

	ps := env.state(t, "deepseek")
	if ps.TotalTokens != 120 {
		t.Fatalf("total_tokens = %d, want 120", ps.TotalTokens)
	}
	if ps.TotalPromptTokens != 100 {
		t.Fatalf("total_prompt_tokens = %d, want 100", ps.TotalPromptTokens)
	}
	if ps.TotalCompletionTokens != 20 {
		t.Fatalf("total_completion_tokens = %d, want 20", ps.TotalCompletionTokens)
	}
	if ps.TotalRequests != 1 {
		t.Fatalf("total_requests = %d, want 1", ps.TotalRequests)
	}

	// Second call must accumulate, not overwrite, and must not double count.
	if _, err := client.IdentifyMovie(testPrompt); err != nil {
		t.Fatalf("second IdentifyMovie: %v", err)
	}

	// Assert on the persisted columns, not the in-memory struct.
	if got := env.queryInt(t, `SELECT total_tokens FROM provider_state WHERE provider_name = 'deepseek'`); got != 240 {
		t.Fatalf("persisted total_tokens = %d, want 240", got)
	}
	if got := env.queryInt(t, `SELECT total_prompt_tokens FROM provider_state WHERE provider_name = 'deepseek'`); got != 200 {
		t.Fatalf("persisted total_prompt_tokens = %d, want 200", got)
	}
	if got := env.queryInt(t, `SELECT total_completion_tokens FROM provider_state WHERE provider_name = 'deepseek'`); got != 40 {
		t.Fatalf("persisted total_completion_tokens = %d, want 40", got)
	}
	if got := env.queryInt(t, `SELECT total_requests FROM provider_state WHERE provider_name = 'deepseek'`); got != 2 {
		t.Fatalf("persisted total_requests = %d, want 2", got)
	}
	if got := stub.calls(); got != 2 {
		t.Fatalf("server saw %d calls, want 2", got)
	}
}

// ---------------------------------------------------------------------------
// fallback chain
// ---------------------------------------------------------------------------

func TestIdentifyMovie_FallsBackOnServerError(t *testing.T) {
	env := newTestEnv(t)

	bad := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusInternalServerError, `{"error":"upstream exploded"}`
	})
	good := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusOK, anthropicBody(fenced(identJSON("The Matrix", 1999, 0.91)))
	})

	client := newTestClient(t, env, ExecutionConfig{},
		providerConfig("primary", "openai", bad.url(), 90),
		providerConfig("secondary", "anthropic", good.url(), 50),
	)

	result, err := client.IdentifyMovie(testPrompt)
	if err != nil {
		t.Fatalf("IdentifyMovie: %v", err)
	}
	if result == nil || result.Title != "The Matrix" {
		t.Fatalf("fallback provider result not used: %+v", result)
	}
	if bad.calls() != 1 || good.calls() != 1 {
		t.Fatalf("calls: primary=%d secondary=%d, want 1/1", bad.calls(), good.calls())
	}

	ps := env.state(t, "primary")
	if ps.State != ProviderStateCoolingDown {
		t.Fatalf("primary state = %q, want %q", ps.State, ProviderStateCoolingDown)
	}
	if ps.LastErrorCode == nil || *ps.LastErrorCode != 500 {
		t.Fatalf("primary last_error_code = %v, want 500", ps.LastErrorCode)
	}
	if ps.ConsecutiveFailures != 1 {
		t.Fatalf("primary consecutive_failures = %d, want 1", ps.ConsecutiveFailures)
	}
	if ps.TotalFailures != 1 {
		t.Fatalf("primary total_failures = %d, want 1", ps.TotalFailures)
	}

	// The winning provider must not be marked failed.
	secondary := env.state(t, "secondary")
	if secondary.TotalFailures != 0 {
		t.Fatalf("secondary total_failures = %d, want 0", secondary.TotalFailures)
	}
}

func TestIdentifyMovie_FallsBackBelowQualityScore(t *testing.T) {
	env := newTestEnv(t)

	unconfident := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusOK, openAIBody(fenced(identJSON("Matrix Reloaded", 2003, 0.40)))
	})
	confident := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusOK, ollamaBody(fenced(identJSON("The Matrix", 1999, 0.92)))
	})

	client := newTestClient(t, env, ExecutionConfig{FallbackBelowQualityScore: 60},
		providerConfig("unconfident", "openai", unconfident.url(), 90),
		providerConfig("confident", "ollama", confident.url(), 50),
	)

	result, err := client.IdentifyMovie(testPrompt)
	if err != nil {
		t.Fatalf("IdentifyMovie: %v", err)
	}
	if result == nil || result.Title != "The Matrix" || result.Year != 1999 {
		t.Fatalf("expected fallback provider answer, got %+v", result)
	}
	if unconfident.calls() != 1 || confident.calls() != 1 {
		t.Fatalf("calls: first=%d second=%d, want 1/1", unconfident.calls(), confident.calls())
	}

	// Low confidence is not a transport failure: state stays healthy.
	ps := env.state(t, "unconfident")
	if ps.TotalFailures != 0 || ps.ConsecutiveFailures != 0 {
		t.Fatalf("low-confidence provider wrongly marked failed: %+v", ps)
	}
	if ps.State != ProviderStateHealthy {
		t.Fatalf("low-confidence provider state = %q, want healthy", ps.State)
	}

	// With the threshold disabled the first (higher quality) provider wins.
	env2 := newTestEnv(t)
	client2 := newTestClient(t, env2, ExecutionConfig{},
		providerConfig("unconfident", "openai", unconfident.url(), 90),
		providerConfig("confident", "ollama", confident.url(), 50),
	)
	result2, err := client2.IdentifyMovie(testPrompt)
	if err != nil {
		t.Fatalf("IdentifyMovie (no threshold): %v", err)
	}
	if result2 == nil || result2.Title != "Matrix Reloaded" {
		t.Fatalf("expected highest-quality provider answer without threshold, got %+v", result2)
	}
}

// ---------------------------------------------------------------------------
// auth failures
// ---------------------------------------------------------------------------

func TestIdentifyMovie_AuthFailurePersistsState(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			env := newTestEnv(t)

			denied := newStubProvider(t, func(int, string) (int, string) {
				return status, `{"error":"invalid api key"}`
			})
			good := newStubProvider(t, func(int, string) (int, string) {
				return http.StatusOK, openAIBody(fenced(identJSON("The Matrix", 1999, 0.88)))
			})

			client := newTestClient(t, env, ExecutionConfig{},
				providerConfig("denied", "deepseek", denied.url(), 90),
				providerConfig("good", "deepseek", good.url(), 50),
			)

			if _, err := client.IdentifyMovie(testPrompt); err != nil {
				t.Fatalf("IdentifyMovie: %v", err)
			}

			ps := env.state(t, "denied")
			if ps.State != ProviderStateAuthFailed {
				t.Fatalf("state = %q, want %q", ps.State, ProviderStateAuthFailed)
			}
			if ps.LastErrorCode == nil || *ps.LastErrorCode != status {
				t.Fatalf("last_error_code = %v, want %d", ps.LastErrorCode, status)
			}
			if ps.TotalAuthFailures != 1 {
				t.Fatalf("total_auth_failures = %d, want 1 (one HTTP event, one count)", ps.TotalAuthFailures)
			}
			if ps.TotalFailures != 1 {
				t.Fatalf("total_failures = %d, want 1", ps.TotalFailures)
			}
			if ps.ConsecutiveFailures != 1 {
				t.Fatalf("consecutive_failures = %d, want 1", ps.ConsecutiveFailures)
			}
			if !ps.CooldownUntil.After(time.Now().UTC().Add(23 * time.Hour)) {
				t.Fatalf("cooldown_until = %v, want ~24h in the future", ps.CooldownUntil)
			}
			if got := env.queryInt(t, `SELECT total_auth_failures FROM provider_state WHERE provider_name = 'denied'`); got != 1 {
				t.Fatalf("persisted total_auth_failures = %d, want 1", got)
			}

			// Second call must skip the auth-failed provider entirely.
			if _, err := client.IdentifyMovie(testPrompt); err != nil {
				t.Fatalf("second IdentifyMovie: %v", err)
			}
			if denied.calls() != 1 {
				t.Fatalf("auth-failed provider was called again: %d calls", denied.calls())
			}
			if good.calls() != 2 {
				t.Fatalf("healthy provider calls = %d, want 2", good.calls())
			}
		})
	}
}

// ---------------------------------------------------------------------------
// rate limits and cooldown
// ---------------------------------------------------------------------------

func TestIdentifyMovie_RateLimitCooldownSkipsProvider(t *testing.T) {
	env := newTestEnv(t)

	limited := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusTooManyRequests, `{"error":"rate limited"}`
	})
	good := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusOK, openAIBody(fenced(identJSON("The Matrix", 1999, 0.90)))
	})

	client := newTestClient(t, env, ExecutionConfig{},
		providerConfig("limited", "deepseek", limited.url(), 90),
		providerConfig("good", "deepseek", good.url(), 50),
	)

	if _, err := client.IdentifyMovie(testPrompt); err != nil {
		t.Fatalf("first IdentifyMovie: %v", err)
	}

	ps := env.state(t, "limited")
	if ps.State != ProviderStateCoolingDown {
		t.Fatalf("state = %q, want %q", ps.State, ProviderStateCoolingDown)
	}
	if ps.LastErrorCode == nil || *ps.LastErrorCode != http.StatusTooManyRequests {
		t.Fatalf("last_error_code = %v, want 429", ps.LastErrorCode)
	}
	if ps.ConsecutiveFailures != 1 {
		t.Fatalf("consecutive_failures = %d, want 1 (one HTTP 429 event, one count)", ps.ConsecutiveFailures)
	}
	if !ps.CooldownUntil.After(time.Now().UTC()) {
		t.Fatalf("cooldown_until = %v, want in the future", ps.CooldownUntil)
	}

	// While cooling down the provider must be skipped, not re-called.
	if _, err := client.IdentifyMovie(testPrompt); err != nil {
		t.Fatalf("second IdentifyMovie: %v", err)
	}
	if limited.calls() != 1 {
		t.Fatalf("cooling-down provider was called again: %d calls", limited.calls())
	}
	if good.calls() != 2 {
		t.Fatalf("healthy provider calls = %d, want 2", good.calls())
	}
	if after := env.state(t, "limited"); after.ConsecutiveFailures != 1 {
		t.Fatalf("skip must not increment failures, got %d", after.ConsecutiveFailures)
	}
}

func TestRecordProviderFailure_CooldownCappedAtMax(t *testing.T) {
	env := newTestEnv(t)

	// "llm" has a 5s base cooldown, so 5 * 2^8 = 1280s uncapped.
	env.setState(t, "llm", ProviderStateHealthy, time.Now().UTC(), 8)

	bad := newStubProvider(t, func(int, string) (int, string) {
		return http.StatusInternalServerError, `{"error":"boom"}`
	})
	client := newTestClient(t, env, ExecutionConfig{}, providerConfig("llm", "openai", bad.url(), 90))

	if _, err := client.IdentifyMovie(testPrompt); err == nil {
		t.Fatal("expected error when the only provider fails")
	}

	ps := env.state(t, "llm")
	if ps.ConsecutiveFailures != 9 {
		t.Fatalf("consecutive_failures = %d, want 9", ps.ConsecutiveFailures)
	}
	cooldown := time.Until(ps.CooldownUntil)
	if cooldown > (MaxCooldownSeconds+5)*time.Second || cooldown < (MaxCooldownSeconds-5)*time.Second {
		t.Fatalf("cooldown = %v, want ~%ds (capped)", cooldown, MaxCooldownSeconds)
	}
	if got := env.queryInt(t, `SELECT cooldown_seconds FROM provider_events WHERE provider_name = 'llm' AND event_type = 'cooldown_start' ORDER BY id DESC LIMIT 1`); got != MaxCooldownSeconds {
		t.Fatalf("recorded cooldown_seconds = %d, want %d", got, MaxCooldownSeconds)
	}
	if got := env.queryInt(t, `SELECT consecutive_failures FROM provider_state WHERE provider_name = 'llm'`); got != 9 {
		t.Fatalf("persisted consecutive_failures = %d, want 9", got)
	}
}

// ---------------------------------------------------------------------------
// total failure
// ---------------------------------------------------------------------------

func TestIdentifyMovie_AllProvidersFail(t *testing.T) {
	env := newTestEnv(t)

	a := newStubProvider(t, func(int, string) (int, string) { return http.StatusInternalServerError, `{"error":"a"}` })
	b := newStubProvider(t, func(int, string) (int, string) { return http.StatusBadGateway, `{"error":"b"}` })

	client := newTestClient(t, env, ExecutionConfig{},
		providerConfig("a", "openai", a.url(), 90),
		providerConfig("b", "anthropic", b.url(), 80),
	)

	result, err := client.IdentifyMovie(testPrompt)
	if err == nil {
		t.Fatal("expected an error when every provider fails")
	}
	if result != nil {
		t.Fatalf("expected nil result, got %+v", result)
	}
	if !strings.Contains(err.Error(), "all LLM providers failed") {
		t.Fatalf("unexpected error text: %v", err)
	}
	if !strings.Contains(err.Error(), "502") {
		t.Fatalf("error should carry the last provider failure: %v", err)
	}
	if a.calls() != 1 || b.calls() != 1 {
		t.Fatalf("calls: a=%d b=%d, want 1/1", a.calls(), b.calls())
	}
}

func TestIdentifyMovie_AllProvidersCoolingDown(t *testing.T) {
	env := newTestEnv(t)
	future := time.Now().UTC().Add(10 * time.Minute)
	env.setState(t, "alpha", ProviderStateCoolingDown, future, 1)
	env.setState(t, "beta", ProviderStateCoolingDown, future, 1)

	a := newStubProvider(t, nil)
	b := newStubProvider(t, nil)

	client := newTestClient(t, env, ExecutionConfig{},
		providerConfig("alpha", "openai", a.url(), 90),
		providerConfig("beta", "openai", b.url(), 80),
	)

	result, err := client.IdentifyMovie(testPrompt)
	if err == nil {
		t.Fatal("expected an error when every provider is cooling down")
	}
	if result != nil {
		t.Fatalf("expected nil result, got %+v", result)
	}
	if strings.Contains(err.Error(), "%!w(") {
		t.Fatalf("error formats a nil wrapped error: %v", err)
	}
	if a.calls() != 0 || b.calls() != 0 {
		t.Fatalf("cooling-down providers were called: a=%d b=%d", a.calls(), b.calls())
	}
}

// ---------------------------------------------------------------------------
// postJSON retry behaviour
// ---------------------------------------------------------------------------

func TestPostJSON_RetryResendsFullRequestBody(t *testing.T) {
	env := newTestEnv(t)
	success := openAIBody(fenced(identJSON("The Matrix", 1999, 0.93)))

	stub := newStubProvider(t, func(call int, _ string) (int, string) {
		if call == 1 {
			return http.StatusInternalServerError, `{"error":"transient"}`
		}
		return http.StatusOK, success
	})

	p := providerConfig("retry", "deepseek", stub.url(), 90)
	client := newTestClient(t, env, ExecutionConfig{MaxRetries: ptr(1)}, p)

	result, err := client.IdentifyMovie(testPrompt)
	if err != nil {
		t.Fatalf("IdentifyMovie: %v (retry must resend a usable request body)", err)
	}
	if result == nil || result.Title != "The Matrix" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := stub.calls(); got != 2 {
		t.Fatalf("server saw %d attempts, want 2", got)
	}

	// The retried request must carry the same complete JSON payload, not an
	// empty body from an already-consumed reader.
	for i := 0; i < 2; i++ {
		body := stub.body(i)
		if body == "" {
			t.Fatalf("attempt %d sent an empty body", i+1)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("attempt %d body is not valid JSON: %v (%q)", i+1, err, body)
		}
		if payload["model"] != "test-model-retry" {
			t.Fatalf("attempt %d model = %v, want test-model-retry", i+1, payload["model"])
		}
		msgs, ok := payload["messages"].([]any)
		if !ok || len(msgs) != 2 {
			t.Fatalf("attempt %d messages = %v, want 2 messages", i+1, payload["messages"])
		}
	}
	if stub.body(0) != stub.body(1) {
		t.Fatalf("retry body differs from original:\nfirst=%q\nsecond=%q", stub.body(0), stub.body(1))
	}
}

func TestIdentifyMovie_ZeroTimeoutSecondsIsNotAZeroDurationTimeout(t *testing.T) {
	env := newTestEnv(t)

	slow := newStubProvider(t, func(int, string) (int, string) {
		time.Sleep(120 * time.Millisecond)
		return http.StatusOK, openAIBody(fenced(identJSON("The Matrix", 1999, 0.95)))
	})

	exec := ExecutionConfig{TimeoutSeconds: ptr(0), MaxRetries: ptr(0)}
	client := newTestClient(t, env, exec, providerConfig("slow", "openai", slow.url(), 90))
	if client.http.Timeout != 0 {
		t.Fatalf("http client timeout = %v, want 0 (no timeout)", client.http.Timeout)
	}

	result, err := client.IdentifyMovie(testPrompt)
	if err != nil {
		t.Fatalf("zero timeout must mean \"no timeout\", got: %v", err)
	}
	if result == nil || result.Title != "The Matrix" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

// ---------------------------------------------------------------------------
// unit-level helpers
// ---------------------------------------------------------------------------

func TestParseIdentification(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantTitle string
		wantYear  int
		wantConf  float64
		wantErr   bool
	}{
		{name: "bare json", in: `{"title":"The Matrix","year":1999,"confidence":0.97}`, wantTitle: "The Matrix", wantYear: 1999, wantConf: 0.97},
		{name: "fenced json", in: "```json\n{\"title\":\"Heat\",\"year\":1995,\"confidence\":0.5}\n```", wantTitle: "Heat", wantYear: 1995, wantConf: 0.5},
		{name: "fenced without language", in: "```\n{\"title\":\"Heat\",\"year\":1995,\"confidence\":0.5}\n```", wantTitle: "Heat", wantYear: 1995, wantConf: 0.5},
		{name: "surrounding whitespace", in: "\n\t  {\"title\":\"Alien\",\"year\":1979,\"confidence\":0.8}  \n", wantTitle: "Alien", wantYear: 1979, wantConf: 0.8},
		{name: "missing fields", in: `{"title":"Alien"}`, wantTitle: "Alien"},
		{name: "unknown fields ignored", in: `{"title":"Alien","year":1979,"tmdb_id":348,"extra":{"a":1}}`, wantTitle: "Alien", wantYear: 1979},
		{name: "garbage", in: "I am sorry, I cannot identify this movie.", wantErr: true},
		{name: "empty", in: "   ", wantErr: true},
		{name: "truncated json", in: `{"title":"Alien","year":`, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseIdentification(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Title != tc.wantTitle {
				t.Fatalf("title = %q, want %q", got.Title, tc.wantTitle)
			}
			if got.Year != tc.wantYear {
				t.Fatalf("year = %d, want %d", got.Year, tc.wantYear)
			}
			if got.Confidence != tc.wantConf {
				t.Fatalf("confidence = %v, want %v", got.Confidence, tc.wantConf)
			}
		})
	}
}

func TestExtractProviderError(t *testing.T) {
	cases := []struct {
		name string
		in   error
		want *int
	}{
		{name: "nil error", in: nil, want: nil},
		{name: "rate limit", in: fmt.Errorf("status 429: slow down"), want: ptr(429)},
		{name: "unauthorized", in: fmt.Errorf("status 401: bad key"), want: ptr(401)},
		{name: "forbidden", in: fmt.Errorf("status 403: no"), want: ptr(403)},
		{name: "wrapped status", in: fmt.Errorf("request failed after 2 retries: %w", fmt.Errorf("status 503: unavailable")), want: ptr(503)},
		{name: "no code", in: fmt.Errorf("dial tcp: connection refused"), want: nil},
		{name: "two digits only", in: fmt.Errorf("error 42"), want: nil},
		{name: "out of range", in: fmt.Errorf("uid 999 is invalid"), want: nil},
		{name: "prefix digits", in: fmt.Errorf("code=4001 token"), want: ptr(400)},
		{name: "codeless text", in: fmt.Errorf("timeout waiting for headers"), want: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractProviderError(tc.in)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("got %d, want nil", *got)
				}
				return
			}
			if got == nil {
				t.Fatalf("got nil, want %d", *tc.want)
			}
			if *got != *tc.want {
				t.Fatalf("got %d, want %d", *got, *tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// config defaulting
// ---------------------------------------------------------------------------

func TestLLMConfigValidate_PointerDefaults(t *testing.T) {
	t.Run("nil pointers get defaults", func(t *testing.T) {
		cfg := &LLMConfig{Providers: []ProviderConfig{{Name: "p", Enabled: true}}}
		if err := cfg.validate(); err != nil {
			t.Fatalf("validate: %v", err)
		}
		if cfg.Execution.TimeoutSeconds == nil || *cfg.Execution.TimeoutSeconds != 60 {
			t.Fatalf("TimeoutSeconds = %v, want 60", cfg.Execution.TimeoutSeconds)
		}
		if cfg.Execution.MaxRetries == nil || *cfg.Execution.MaxRetries != 2 {
			t.Fatalf("MaxRetries = %v, want 2", cfg.Execution.MaxRetries)
		}
	})

	t.Run("explicit zero is preserved", func(t *testing.T) {
		cfg := &LLMConfig{
			Providers: []ProviderConfig{{Name: "p", Enabled: true}},
			Execution: ExecutionConfig{TimeoutSeconds: ptr(0), MaxRetries: ptr(0)},
		}
		if err := cfg.validate(); err != nil {
			t.Fatalf("validate: %v", err)
		}
		if *cfg.Execution.TimeoutSeconds != 0 {
			t.Fatalf("TimeoutSeconds = %d, want 0 (explicit zero must be respected)", *cfg.Execution.TimeoutSeconds)
		}
		if *cfg.Execution.MaxRetries != 0 {
			t.Fatalf("MaxRetries = %d, want 0 (explicit zero must be respected)", *cfg.Execution.MaxRetries)
		}
	})

	t.Run("no providers is an error", func(t *testing.T) {
		cfg := &LLMConfig{}
		if err := cfg.validate(); err == nil {
			t.Fatal("expected an error for an empty provider list")
		}
	})

	t.Run("LoadLLMConfig round trip", func(t *testing.T) {
		dir := t.TempDir()

		defaulted := filepath.Join(dir, "defaulted.yaml")
		if err := os.WriteFile(defaulted, []byte(`
providers:
  - name: deepseek
    type: deepseek
    base_url: http://127.0.0.1:1
    enabled: true
execution:
  fallback_below_quality_score: 60
`), 0o600); err != nil {
			t.Fatalf("write yaml: %v", err)
		}
		cfg, err := LoadLLMConfig(defaulted)
		if err != nil {
			t.Fatalf("LoadLLMConfig: %v", err)
		}
		if *cfg.Execution.TimeoutSeconds != 60 || *cfg.Execution.MaxRetries != 2 {
			t.Fatalf("defaults = %d/%d, want 60/2", *cfg.Execution.TimeoutSeconds, *cfg.Execution.MaxRetries)
		}

		explicitZero := filepath.Join(dir, "zero.yaml")
		if err := os.WriteFile(explicitZero, []byte(`
providers:
  - name: deepseek
    type: deepseek
    base_url: http://127.0.0.1:1
    enabled: true
execution:
  timeout_seconds: 0
  max_retries: 0
`), 0o600); err != nil {
			t.Fatalf("write yaml: %v", err)
		}
		cfg, err = LoadLLMConfig(explicitZero)
		if err != nil {
			t.Fatalf("LoadLLMConfig: %v", err)
		}
		if *cfg.Execution.TimeoutSeconds != 0 || *cfg.Execution.MaxRetries != 0 {
			t.Fatalf("explicit zeros = %d/%d, want 0/0", *cfg.Execution.TimeoutSeconds, *cfg.Execution.MaxRetries)
		}

		if _, err := LoadLLMConfig(filepath.Join(dir, "missing.yaml")); err == nil {
			t.Fatal("expected an error for a missing config file")
		}
	})
}
