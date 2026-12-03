// Package providers contains the built-in adapters that express llm-catalog's
// existing enrichment integrations (TMDB, OMDb, Trakt, Watchmode, Simkl, Fanart.tv)
// and the LLM chain as implementations of the pkg/provider contracts.
//
// The adapters are deliberately thin: each one wraps a client that already exists in
// internal/metadata or internal/llm and maps its response types onto the provider
// types. No adapter decides which movie is "the right one", retries, or invents data —
// that belongs to the enricher and to the registry. The two jobs an adapter does own
// are:
//
//  1. Translation. Client response -> provider.Candidate / Record / Availability /
//     Artwork, and nothing more.
//  2. Outcome classification. A provider that answered "I have no match" is healthy
//     and returns an empty result with a nil error. A provider that failed (rejected
//     credential, network fault, 5xx, unparsable payload) returns an error, because
//     conflating the two is what makes a scan silently skip a working source: the
//     historical bug this package exists to prevent.
package providers

// Wiring only: this file binds the built-in adapters to pkg/provider contracts and
// their configured priorities. It contains no domain logic.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"llm-catalog/internal/config"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// The stable provider ids. They are the keys used in configuration, in the REST API
// and in the database, so they must never change once shipped; the UI and the
// persisted operator overrides both key off them.
const (
	ProviderTMDB      = "tmdb"
	ProviderOMDB      = "omdb"
	ProviderTrakt     = "trakt"
	ProviderWatchmode = "watchmode"
	ProviderSimkl     = "simkl"
	ProviderFanart    = "fanart"
	ProviderLLM       = "llm"
)

// Default priorities. Lower runs first, so the source with the best data and the
// widest coverage is asked before the ones that only fill gaps.
//
// internal/config carries no provider priority list today (it has per-provider
// rate_limit_per_second and timeout_seconds only), so these constants are the
// effective defaults and internal/config is not extended with a second source of
// truth. An operator who needs a different order changes it through
// provider.Registry.SetPriority, which persists the override.
const (
	PriorityTMDB      = 10
	PriorityOMDB      = 20
	PriorityTrakt     = 30
	PriorityWatchmode = 40
	PrioritySimkl     = 50
	PriorityFanart    = 60
	PriorityLLM       = 100
)

// healthFunc reports one provider's health. It is a function rather than an imported
// monitor so an adapter carries no dependency on how health is observed, and so a nil
// value is a meaningful "nobody has observed this provider".
type healthFunc func(ctx context.Context) provider.Health

// HealthFunc reports the health an owner (a health monitor, a cooldown tracker, an
// admin probe) currently observes for the named provider.
//
// The provider id is a parameter rather than one function per provider because the
// caller's source of truth is almost always keyed by provider id. A nil HealthFunc is
// valid and means "no observation exists": every adapter then reports HealthUnknown
// instead of inventing a state.
type HealthFunc func(ctx context.Context, providerID string) provider.Health

// dormant carries the reason a provider was registered switched off.
//
// Health and Enabled are separate facts in provider.View on purpose, and this field
// keeps the reason attached to the provider itself so that Health can explain the
// silence. It is a fallback: a live observation always wins, because an operator can
// enable a dormant provider and reality then becomes the better answer.
type dormant struct {
	reason string
}

// Option adjusts how DefaultRegistry wires the built-in adapters.
type Option func(*registryOptions)

// registryOptions is the mutable state an Option may set.
type registryOptions struct {
	executor ChatExecutor
}

// WithLLMChatExecutor supplies the prompt executor behind the "llm" provider.
//
// The existing LLM client (internal/llm.Client) cannot be built without the SQLite
// provider-state manager, so DefaultRegistry cannot construct it from configuration
// alone. A caller that already owns the database passes the executor here — see
// IdentificationChat — and the llm provider is registered enabled. Without it the
// provider is still registered, switched off, with a reason that says exactly what to
// pass, so the gap is visible in the provider list instead of silently absent.
func WithLLMChatExecutor(executor ChatExecutor) Option {
	return func(o *registryOptions) { o.executor = executor }
}

// DefaultRegistry builds the registry the service starts with: all seven built-in
// adapters, each at its default priority, enabled when its configuration can actually
// reach the provider and registered-but-disabled with an actionable reason when it
// cannot.
//
// healthFn may be nil. Wiring never performs I/O against a provider, so building the
// registry cannot fail because a provider is down; the only errors returned are
// programming errors (a nil client, a duplicate id, a capability a provider does not
// implement), which must stop the process rather than surface later as a silent skip.
func DefaultRegistry(cfg *config.Config, healthFn HealthFunc, opts ...Option) (*provider.Registry, error) {
	if cfg == nil {
		return nil, errors.New("providers: default registry requires a configuration")
	}

	var options registryOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}

	reg := provider.NewRegistry(nil)
	probe := probeFor(healthFn)

	tmdbProvider, err := NewTMDBProvider(metadata.NewTMDBClient(cfg.TMDB), cfg.TMDB.ImageBaseURL, probe(ProviderTMDB))
	if err != nil {
		return nil, err
	}
	tmdbReason := ""
	if cfg.TMDB.APIKey == "" && cfg.TMDB.APIReadAccessToken == "" {
		tmdbReason = "registered disabled: tmdb.api_key and tmdb.api_read_access_token are both empty, " +
			"so every tmdb call would be rejected; set one of them in config.yaml and enable this provider"
	}
	if err := registerAdapter(reg, tmdbProvider, &tmdbProvider.dormant, PriorityTMDB, tmdbReason); err != nil {
		return nil, err
	}

	omdbProvider, err := NewOMDBProvider(metadata.NewOMDBClient(cfg.OMDB), probe(ProviderOMDB))
	if err != nil {
		return nil, err
	}
	omdbReason := ""
	if len(cfg.OMDB.APIKeys) == 0 && cfg.OMDB.APIKey == "" {
		omdbReason = "registered disabled: omdb.api_keys and omdb.api_key are both empty, " +
			"so every omdb call would be rejected; set one of them in config.yaml and enable this provider"
	}
	if err := registerAdapter(reg, omdbProvider, &omdbProvider.dormant, PriorityOMDB, omdbReason); err != nil {
		return nil, err
	}

	traktProvider, err := NewTraktProvider(metadata.NewTraktClient(cfg.Trakt), probe(ProviderTrakt))
	if err != nil {
		return nil, err
	}
	traktReason := ""
	if strings.TrimSpace(cfg.Trakt.ClientID) == "" {
		traktReason = "registered disabled: trakt.client_id is empty, so Trakt would answer 401 to every request; " +
			"create a Trakt API app, set trakt.client_id in config.yaml and enable this provider"
	}
	if err := registerAdapter(reg, traktProvider, &traktProvider.dormant, PriorityTrakt, traktReason); err != nil {
		return nil, err
	}

	watchmodeProvider, err := NewWatchmodeProvider(metadata.NewWatchmodeClient(cfg.Watchmode), probe(ProviderWatchmode))
	if err != nil {
		return nil, err
	}
	watchmodeReason := ""
	if strings.TrimSpace(cfg.Watchmode.APIKey) == "" {
		watchmodeReason = "registered disabled: watchmode.api_key is empty, so Watchmode would answer 401 to every request; " +
			"set watchmode.api_key in config.yaml and enable this provider"
	}
	if err := registerAdapter(reg, watchmodeProvider, &watchmodeProvider.dormant, PriorityWatchmode, watchmodeReason); err != nil {
		return nil, err
	}

	simklProvider, err := NewSimklProvider(metadata.NewSimklClient(cfg.Simkl), probe(ProviderSimkl))
	if err != nil {
		return nil, err
	}
	// Simkl is switched off at registration on purpose, even when a client id is
	// configured: the observed failure is a client id that is really the Trakt one,
	// and guessing here would just move the failure to scan time.
	if err := registerAdapter(reg, simklProvider, &simklProvider.dormant, PrioritySimkl, simklDormantReason); err != nil {
		return nil, err
	}

	fanartProvider, err := NewFanartProvider(metadata.NewFanartClient(cfg.FanartTV), probe(ProviderFanart))
	if err != nil {
		return nil, err
	}
	fanartReason := ""
	if strings.TrimSpace(cfg.FanartTV.APIKey) == "" {
		fanartReason = "registered disabled: fanart_tv.api_key is empty, so Fanart.tv would answer 401 to every request; " +
			"set fanart_tv.api_key in config.yaml and enable this provider"
	}
	if err := registerAdapter(reg, fanartProvider, &fanartProvider.dormant, PriorityFanart, fanartReason); err != nil {
		return nil, err
	}

	llmProvider, err := NewLLMProvider(options.executor, probe(ProviderLLM))
	if err != nil {
		return nil, err
	}
	llmReason := ""
	if options.executor == nil {
		llmReason = llmDormantReason(cfg.LLM.ConfigPath)
	}
	if err := registerAdapter(reg, llmProvider, &llmProvider.dormant, PriorityLLM, llmReason); err != nil {
		return nil, err
	}

	return reg, nil
}

// registerAdapter registers p, deriving its enabled state from reason: a provider with
// no reason is usable and starts on, and a provider with a reason starts off carrying
// that reason for Health to report honestly.
func registerAdapter(reg *provider.Registry, p provider.Provider, dorm *dormant, priority int, reason string) error {
	enabled := reason == ""
	if !enabled {
		dorm.reason = reason
	}
	return reg.Register(p,
		provider.WithPriority(priority),
		provider.WithEnabled(enabled),
		provider.WithSource(provider.SourceBuiltin),
	)
}

// probeFor adapts a registry-wide HealthFunc into the per-provider healthFunc an
// adapter holds, keeping the nil case nil so adapters can tell "no observation" from
// "observed as unknown".
func probeFor(healthFn HealthFunc) func(providerID string) healthFunc {
	if healthFn == nil {
		return func(string) healthFunc { return nil }
	}
	return func(providerID string) healthFunc {
		return func(ctx context.Context) provider.Health { return healthFn(ctx, providerID) }
	}
}

// llmDormantReason explains why the llm provider is switched off, in terms the
// operator can act on immediately: the file to fix, or the exact option to pass.
func llmDormantReason(configPath string) string {
	path := strings.TrimSpace(configPath)
	if path == "" {
		return "registered disabled: llm.config_path is empty, so there is no LLM provider chain to call; " +
			"set llm.config_path in config.yaml and enable this provider"
	}
	llmCfg, err := llm.LoadLLMConfig(path)
	if err != nil {
		return fmt.Sprintf("registered disabled: llm.config_path %q could not be loaded (%v); "+
			"fix that file, then pass WithLLMChatExecutor(IdentificationChat(client)) to DefaultRegistry", path, err)
	}
	enabled := len(llmCfg.EnabledProviders())
	if enabled == 0 {
		return fmt.Sprintf("registered disabled: llm.config_path %q defines no enabled provider, so every chat would fail; "+
			"enable a provider there, then pass WithLLMChatExecutor(IdentificationChat(client)) to DefaultRegistry", path)
	}
	return fmt.Sprintf("registered disabled: llm.config_path %q has %d enabled provider(s) but no prompt executor was supplied; "+
		"pass WithLLMChatExecutor(IdentificationChat(client)) to DefaultRegistry to turn this provider on",
		path, enabled)
}

// healthFrom derives an adapter's Health report.
//
// A live observation always wins, because reality beats a registration-time guess. When
// nothing has observed the provider, a dormant provider reports HealthDisabled with the
// reason it was switched off, and a provider nobody has evidence about reports
// HealthUnknown. Neither path invents a state: "unknown" is the correct answer to "is it
// answering?" when nobody has asked.
func healthFrom(ctx context.Context, probe healthFunc, dormantReason string) provider.Health {
	if probe != nil {
		if h := normaliseHealth(probe(ctx)); h.State != provider.HealthUnknown || h.Reason != "" {
			return h
		}
	}
	if dormantReason != "" {
		return provider.Health{State: provider.HealthDisabled, Reason: dormantReason}
	}
	return provider.Health{State: provider.HealthUnknown}
}

// normaliseHealth turns an observation into one this package is willing to report: an
// unrecognised state becomes HealthUnknown, and a state that stops the provider being
// used must carry a reason a human can act on, because a bare unusable state is a
// defect the operator cannot diagnose.
func normaliseHealth(h provider.Health) provider.Health {
	switch h.State {
	case provider.HealthHealthy, provider.HealthDegraded, provider.HealthCoolingDown,
		provider.HealthAuthFailed, provider.HealthDisabled, provider.HealthUnknown:
	default:
		reason := fmt.Sprintf("health source reported the unrecognised state %q", string(h.State))
		if strings.TrimSpace(h.Reason) != "" {
			reason += ": " + h.Reason
		}
		return provider.Health{State: provider.HealthUnknown, Reason: reason, RetryAfter: h.RetryAfter}
	}
	if !h.Usable() && strings.TrimSpace(h.Reason) == "" {
		h.Reason = fmt.Sprintf("health source reported %q without saying why, so the cause is unknown; "+
			"check this provider's credentials and upstream status", h.State)
	}
	return h
}

// noMatchMarkers are the phrases the wrapped clients use for a genuine "no such movie".
//
// The clients keep their not-found sentinel unexported, so this is the only signal an
// adapter can see. The markers are deliberately narrow: a phrase that could also appear
// in an auth or network error would turn a real failure into a silent skip, which is the
// expensive direction to be wrong in.
var noMatchMarkers = []string{"not found", "incorrect imdb id"}

// isNoMatch reports whether err means "the provider answered correctly and has no
// match". That answer is healthy: callers must produce an empty result and a nil error.
func isNoMatch(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, marker := range noMatchMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// hasHTTPStatus reports whether err carries the given upstream HTTP status.
//
// Every client in internal/metadata renders a non-success status as "... status %d ...",
// so the status can be recovered without an exported error type. An adapter uses this to
// classify a 404 for a specific id as "no such movie upstream" rather than as a failure.
func hasHTTPStatus(err error, code int) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), fmt.Sprintf("status %d", code))
}

// yearFromText extracts the first four-digit year in s.
//
// Clients hand back years in several shapes — "1999", "1999-03-31", and the
// "1999–2003" range OMDb uses for series — and a Record needs one integer. An
// unparsable value yields 0, which callers read as "unknown", never as year zero.
func yearFromText(s string) int {
	start, digits := -1, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			if start < 0 {
				start = i
			}
			digits++
			if digits == 4 {
				if year, err := strconv.Atoi(s[start : start+4]); err == nil {
					return year
				}
				return 0
			}
			continue
		}
		start, digits = -1, 0
	}
	return 0
}

// parseFloat reads a numeric client field, treating a blank or malformed value as 0.
// Clients describe a missing rating as "" or "N/A"; neither is a zero rating, and both
// must be distinguishable from one.
func parseFloat(s string) float64 {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || strings.EqualFold(trimmed, "N/A") {
		return 0
	}
	value, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return 0
	}
	return value
}

// recordFromMovie maps the shared internal/metadata.Movie onto a provider.Record.
//
// Four of the six clients already convert their payload into metadata.Movie, and doing
// that conversion twice — once for them and once here — is how the two copies drift.
// Rating prefers the explicit IMDb score and falls back to the formatted rating string.
func recordFromMovie(m *metadata.Movie) *provider.Record {
	if m == nil {
		return nil
	}
	rating := m.ScoreIMDB
	if rating == 0 {
		rating = parseFloat(m.Rating)
	}
	return &provider.Record{
		Title:         m.CanonicalTitle,
		OriginalTitle: m.OriginalTitle,
		Year:          m.Year,
		Overview:      m.Plot,
		Runtime:       m.Runtime,
		Genres:        m.Genres,
		TMDBID:        m.TMDBID,
		IMDbID:        m.IMDBID,
		PosterURL:     m.PosterPath,
		BackdropURL:   m.BackdropPath,
		Rating:        rating,
	}
}
