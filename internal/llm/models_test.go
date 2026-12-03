package llm

import (
	"strings"
	"testing"
)

// The default must be the cheap model. This test is the one that decides whether a typo or a
// copied config becomes a bill, so it asserts both directions: known heavy families are caught,
// and cheap models are not blocked (a guard that fires on everything gets switched off).
func TestIsExpensiveModel(t *testing.T) {
	expensive := []string{
		"deepseek-reasoner", "deepseek-r1", "deepseek-r1-distill-llama-70b",
		"gpt-4", "gpt-4o", "gpt-4-turbo", "gpt-5",
		"o1", "o1-mini", "o3-mini",
		"claude-3-opus", "claude-3-5-sonnet", "claude-sonnet-4",
		"llama-3-70b-pro",
	}
	for _, m := range expensive {
		if !IsExpensiveModel(m) {
			t.Errorf("IsExpensiveModel(%q) = false, want true (a heavy model would be allowed by default)", m)
		}
	}

	cheap := []string{
		"deepseek-chat", "claude-3-haiku", "gpt-3.5-turbo", "llama3", "qwen2.5:7b",
		"mistral-small", "gemini-flash", "",
		// Words that merely contain a marker must not trigger it.
		"profile-model", "compromise", "persona-model",
	}
	for _, m := range cheap {
		if IsExpensiveModel(m) {
			t.Errorf("IsExpensiveModel(%q) = true, want false (the guard must not block cheap models)", m)
		}
	}
}

func cfgWith(model string, enabled bool) *LLMConfig {
	return &LLMConfig{
		Providers: []ProviderConfig{{Name: "p", Type: "deepseek", Model: model, Enabled: enabled}},
	}
}

func TestValidate_RefusesExpensiveModelByDefault(t *testing.T) {
	t.Setenv(allowExpensiveEnv, "")
	cfg := cfgWith("deepseek-reasoner", true)
	cfg.Execution.TimeoutSeconds = nil

	err := cfg.validate()
	if err == nil {
		t.Fatal("an enabled expensive model must be refused when expensive models are not allowed")
	}
	if !strings.Contains(err.Error(), "allow_expensive_models") || !strings.Contains(err.Error(), allowExpensiveEnv) {
		t.Fatalf("error must name both ways to opt in, got: %v", err)
	}
}

func TestValidate_AllowsCheapModelByDefault(t *testing.T) {
	t.Setenv(allowExpensiveEnv, "")
	if err := cfgWith("deepseek-chat", true).validate(); err != nil {
		t.Fatalf("the default cheap model must be allowed: %v", err)
	}
}

func TestValidate_ConfigOptInAllowsExpensive(t *testing.T) {
	t.Setenv(allowExpensiveEnv, "")
	cfg := cfgWith("deepseek-reasoner", true)
	cfg.AllowExpensiveModels = true
	if err := cfg.validate(); err != nil {
		t.Fatalf("allow_expensive_models: true must permit a heavy model: %v", err)
	}
}

func TestValidate_EnvOptInAllowsExpensive(t *testing.T) {
	t.Setenv(allowExpensiveEnv, "1")
	if err := cfgWith("deepseek-reasoner", true).validate(); err != nil {
		t.Fatalf("%s=1 must permit a heavy model: %v", allowExpensiveEnv, err)
	}
}

// The environment variable must not be treated as set by values meaning "no".
func TestValidate_EnvOptInRejectsFalsyValues(t *testing.T) {
	for _, v := range []string{"", "0", "false", "no"} {
		t.Setenv(allowExpensiveEnv, v)
		if err := cfgWith("deepseek-reasoner", true).validate(); err == nil {
			t.Errorf("%s=%q must NOT allow a heavy model", allowExpensiveEnv, v)
		}
	}
}

// A disabled provider costs nothing, so it must not block startup: an operator keeping a heavy
// model configured but switched off is doing the right thing.
func TestValidate_DisabledExpensiveProviderIsAllowed(t *testing.T) {
	t.Setenv(allowExpensiveEnv, "")
	if err := cfgWith("deepseek-reasoner", false).validate(); err != nil {
		t.Fatalf("a disabled provider must not block startup: %v", err)
	}
}
