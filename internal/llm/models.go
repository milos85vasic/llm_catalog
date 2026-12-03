package llm

import (
	"fmt"
	"os"
	"strings"
)

// This file is a spend control, not a preference.
//
// A misconfigured model name is an expensive mistake that looks like a working system: the
// pipeline keeps enriching films, and the bill arrives later. The default is therefore the
// cheapest model that does the job, and anything heavier has to be asked for explicitly —
// either in the configuration file or through CATALOG_ALLOW_EXPENSIVE_LLM.
//
// The rule is stated here rather than left to operators because the safe default has to survive
// somebody copying a config from a blog post.

// allowExpensiveEnv is the environment override. Any value other than empty, "0" or "false"
// enables expensive models, which is the convention every other switch in this project uses.
const allowExpensiveEnv = "CATALOG_ALLOW_EXPENSIVE_LLM"

// expensiveMarkers are the model-family fragments that identify a heavy or reasoning variant.
//
// They are matched against the lower-cased model id. Precision matters more than coverage here:
// a marker that also matches a cheap model would force operators to disable the guard for no
// reason, so ambiguous fragments ("pro" on its own, which appears inside many names) are matched
// only as a suffix.
var expensiveMarkers = []string{
	"reasoner", // deepseek-reasoner and equivalents: chain-of-thought, priced far above chat
	"gpt-4",    // the GPT-4 family
	"gpt-5",    // and later
	"o1", "o3", // OpenAI reasoning families
	"opus",   // Anthropic's largest tier
	"sonnet", // Anthropic's mid tier: cheap only relative to opus
	"r1",     // DeepSeek-R1 style reasoning ids
}

// IsExpensiveModel reports whether model belongs to a heavy or reasoning family.
//
// An unknown model is treated as acceptable: this is a guard against the well-known expensive
// tiers, not an allowlist that would reject every new cheap model the moment it ships.
func IsExpensiveModel(model string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if id == "" {
		return false
	}
	for _, marker := range expensiveMarkers {
		if strings.Contains(id, marker) {
			return true
		}
	}
	// "-pro" / ":pro" as a suffix tier, without matching words that merely contain "pro".
	if strings.HasSuffix(id, "-pro") || strings.HasSuffix(id, ":pro") || strings.HasSuffix(id, "/pro") {
		return true
	}
	return false
}

// AllowExpensiveModels reports whether the operator has opted into expensive models.
//
// Configuration wins over the environment only in the sense that either one is sufficient:
// requiring both would be a trap, since an operator who ticks the config box has already made
// the decision knowingly.
func AllowExpensiveModels(cfg *LLMConfig) bool {
	if cfg != nil && cfg.AllowExpensiveModels {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(allowExpensiveEnv))) {
	case "", "0", "false", "no":
		return false
	default:
		return true
	}
}

// validateModelSpend refuses to start with an expensive model unless it was asked for.
//
// It refuses rather than silently substituting a cheaper model: quietly running a different
// model than the operator configured would make every quality comparison in the logs a lie.
func validateModelSpend(cfg *LLMConfig) error {
	if AllowExpensiveModels(cfg) {
		return nil
	}
	for _, p := range cfg.Providers {
		if !p.Enabled || !IsExpensiveModel(p.Model) {
			continue
		}
		return fmt.Errorf(
			"provider %q uses expensive model %q and expensive models are disabled by default; "+
				"set allow_expensive_models: true in the LLM configuration, or %s=1 in the environment, "+
				"only if you intend to pay for it",
			p.Name, p.Model, allowExpensiveEnv)
	}
	return nil
}
