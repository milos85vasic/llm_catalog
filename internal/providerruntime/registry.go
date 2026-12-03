// Package providerruntime builds the provider registry a running llm-catalog process
// uses, and adapts it into the enablement predicate the enricher consults.
//
// It exists because two owners have to be combined and neither is changed to do it:
//
//   - internal/providers owns how the seven built-in adapters are wired: their stable
//     ids, their default priorities, and the reason a dormant adapter reports for itself
//     (Simkl's is the one an operator actually needs). providers.DefaultRegistry is the
//     only thing that can produce that wiring, so it is what this package calls.
//   - pkg/provider owns enablement and persistence, and takes the settings store as a
//     constructor argument (provider.NewRegistry). providers.DefaultRegistry builds its
//     registry without one, and a registry cannot be given a store afterwards.
//
// RegisterDefaults bridges the two: the adapters DefaultRegistry built are re-registered,
// unchanged, into the caller's store-backed registry. Identity, capabilities, priority,
// enabled state, source and the adapter's own health report all survive the move, so the
// result is one registry that lists all seven providers, persists operator overrides, and
// answers the enrichment gate — instead of an empty registry that reports success for a
// setting it never saved, or two registries that disagree about what is enabled.
package providerruntime

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/providers"
	"llm-catalog/pkg/provider"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// RegisterDefaults registers every provider a running catalogue should know about: the
// built-in adapters, then any external (out-of-process) provider the configuration lists under
// external_providers.
//
// dst is expected to be the registry the caller backed with its settings store
// (provider.NewRegistry(db.NewProviderSettingsStore(database))); Load persists the
// operator's overrides onto it. healthFn and opts are passed through to DefaultRegistry
// unchanged — see the options documented there, notably WithLLMChatExecutor.
//
// ExternalProviders returns the providers registered with source "external", resolved to
// their implementations.
//
// The enrichment pipeline builds its provider stages from constants, so it needs the ones it
// cannot know about handed to it explicitly. This is that hand-off: a provider the operator
// configured is discovered by the registry and passed to the pipeline, instead of relying on
// anyone remembering to add a constant for it.
func ExternalProviders(ctx context.Context, registry *provider.Registry) []provider.Provider {
	if registry == nil {
		return nil
	}
	var out []provider.Provider
	for _, view := range registry.List(ctx) {
		if view.Source != provider.SourceExternal {
			continue
		}
		if p, ok := registry.Lookup(view.ID); ok && p != nil {
			out = append(out, p)
		}
	}
	return out
}

// External providers join this same registry (see RegisterExternal) rather than a parallel
// one so they inherit priority ordering, the enable switch, health reporting and the
// enrichment gate, and so a duplicate id against a built-in is refused by the registry that
// already knows about built-ins. A provider that cannot be reached is registered as unusable
// instead of failing the call; only a duplicate id is returned as an error.
//
// The call performs no network I/O of its own: building a registry asks each adapter who it
// is, not whether it is reachable. The one exception is each configured external provider's
// bounded startup describe, which is what fetches its manifest.
func RegisterDefaults(
	ctx context.Context,
	dst *provider.Registry,
	cfg *config.Config,
	healthFn providers.HealthFunc,
	opts ...providers.Option,
) error {
	if dst == nil {
		return errors.New("providerruntime: registering the built-in providers requires a destination registry")
	}

	built, err := providers.DefaultRegistry(cfg, healthFn, opts...)
	if err != nil {
		return fmt.Errorf("providerruntime: building the built-in providers: %w", err)
	}

	// The wiring is read first and applied afterwards, so what is registered into dst is
	// the state DefaultRegistry decided — never a state this package invented.
	views := built.List(ctx)
	instances, err := providerInstances(ctx, built)
	if err != nil {
		return err
	}

	for _, view := range views {
		p, found := instances[view.ID]
		if !found {
			// A registered provider that cannot be read back would silently disappear
			// from the operator's provider list, which is the failure this package
			// exists to prevent. It is reported instead of skipped.
			return fmt.Errorf("providerruntime: provider %q is registered but could not be read back out of the built-in registry", view.ID)
		}
		if err := dst.Register(p,
			provider.WithEnabled(view.Enabled),
			provider.WithPriority(view.Priority),
			provider.WithSource(view.Source),
		); err != nil {
			return fmt.Errorf("providerruntime: registering provider %q: %w", view.ID, err)
		}
	}

	// External providers are registered after the built-ins so the duplicate check that
	// already exists for built-ins also covers them, and so the error it raises names the
	// built-in as the registered party and the external provider as the incoming one.
	return RegisterExternal(ctx, dst, cfg)
}

// EnabledFunc adapts a registry into the enablement predicate the enricher consults
// immediately before each provider call.
//
// The registry is read on every call rather than snapshotted at startup, so `catalog
// providers disable <id>` or PATCH /api/v1/providers/{id} changes what the next enriched
// movie does, with no restart and no second copy of the state to keep in step.
//
// A nil registry means "no registry is wired", and every provider therefore answers as
// enabled: that is the behaviour the enricher had before the registry existed, and it is
// what keeps this adapter usable from a command that has no database.
//
// An id the registry does not know is also reported enabled, and logged once. Refusing to
// call a provider because the wiring asked about a name nobody registered would empty the
// catalogue silently, while calling it fails exactly as it did before; the log entry makes
// the mismatch findable instead of turning it into a mystery outage.
func EnabledFunc(registry *provider.Registry) func(providerID string) bool {
	if registry == nil {
		return func(string) bool { return true }
	}

	var (
		mu              sync.Mutex
		reportedUnknown = make(map[string]bool)
	)
	return func(providerID string) bool {
		// The predicate has no context of its own: it is called from inside provider
		// stages, so the registry read is not cancellable. Reading the registry does no
		// I/O of its own — it snapshots the entry and asks the adapter for its health.
		view, found := registry.Get(context.Background(), providerID)
		if !found {
			mu.Lock()
			firstReport := !reportedUnknown[providerID]
			reportedUnknown[providerID] = true
			mu.Unlock()
			if firstReport {
				slog.Warn("provider is not registered in the registry, so it is treated as enabled",
					"provider", providerID)
			}
			return true
		}
		return view.Enabled
	}
}

// DatabaseChatExecutor returns the option that makes the llm provider callable from the
// llm.yaml this configuration names, using the provider-state tables in database to
// record how the chain behaves.
//
// The result may be nil, and nil is not a silent failure: DefaultRegistry then registers
// the llm provider switched off carrying the exact reason (the file to fix, or the option
// to pass), and this function logs the same cause. A caller that already holds a built
// llm.Client should pass providers.WithLLMChatExecutor(providers.IdentificationChat(client))
// itself rather than have a second client constructed here.
func DatabaseChatExecutor(database *sql.DB, cfg *config.Config) providers.Option {
	if cfg == nil || database == nil {
		return nil
	}

	llmCfg, err := llm.LoadLLMConfig(cfg.LLM.ConfigPath)
	if err != nil {
		slog.Warn("llm provider stays registered but disabled: the LLM configuration could not be loaded",
			"path", cfg.LLM.ConfigPath, "error", err)
		return nil
	}

	psm := db.NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		slog.Warn("llm provider stays registered but disabled: the provider-state tables are unavailable",
			"error", err)
		return nil
	}

	return providers.WithLLMChatExecutor(providers.IdentificationChat(llm.NewClient(llmCfg, psm)))
}

// providerInstances returns every provider registered in reg, keyed by id, including the
// providers reg has switched off.
//
// pkg/provider exposes providers only through capability queries, and ByCapability skips
// disabled entries by design — correct for callers, useless for a wiring layer that has to
// carry a disabled provider across intact. reg here is the throwaway registry
// DefaultRegistry builds with no store, so switching an entry on for the read persists
// nothing (SetEnabled writes through a store that is nil) and calls nothing; each entry is
// put back the way it was before this function returns. The alternative — not reading them
// — would drop a provider from the very list an operator uses to discover it.
func providerInstances(ctx context.Context, reg *provider.Registry) (map[string]provider.Provider, error) {
	instances := make(map[string]provider.Provider, reg.Len())
	collect := func() {
		for _, capability := range provider.AllCapabilities() {
			for _, p := range reg.ByCapability(capability) {
				instances[p.Identity().ID] = p
			}
		}
	}
	collect()

	var hidden []provider.View
	for _, view := range reg.List(ctx) {
		if _, found := instances[view.ID]; !found {
			hidden = append(hidden, view)
		}
	}
	if len(hidden) == 0 {
		return instances, nil
	}

	for _, view := range hidden {
		if err := reg.SetEnabled(ctx, view.ID, true); err != nil {
			return nil, fmt.Errorf("providerruntime: reading switched-off provider %q: %w", view.ID, err)
		}
	}
	collect()
	for _, view := range hidden {
		if err := reg.SetEnabled(ctx, view.ID, view.Enabled); err != nil {
			return nil, fmt.Errorf("providerruntime: restoring provider %q enablement: %w", view.ID, err)
		}
	}
	return instances, nil
}

// ClearFailureState makes a provider eligible to be called again.
//
// This exists because the enrichment gate asks the persisted state whether a provider may be
// called, and an auth failure blocks it for 24 hours. That is the right default - it stops a
// misconfigured provider being hammered - but it created a trap: after fixing the credential
// there was no way to retry short of waiting a day. The catalogue's Simkl provider sat
// switched on but uncalled for exactly this reason.
//
// It works with the existing semantics instead of inventing new ones: it moves cooldown_until
// into the past, which is the same condition the 24-hour auto-reset waits for. The next real
// call decides the state, so nothing is claimed before it is known.
func ClearFailureState(ctx context.Context, database *sql.DB, providerID string) error {
	if database == nil {
		return errors.New("providerruntime: clearing provider state needs a database")
	}
	psm := db.NewProviderStateManager(database)

	return psm.MutateProviderState(providerID, func(ps *db.ProviderState) error {
		ps.CooldownUntil = time.Now().UTC().Add(-time.Second)
		ps.ConsecutiveFailures = 0
		ps.RetryCount = 0
		return nil
	})
}

// HealthFromDatabase reports each provider's health from the state the enrichment pipeline
// has already persisted.
//
// Why this rather than a live probe: the service already tracks health accurately. Calling
// a provider to ask "are you well?" would spend quota on every admin page load and could
// itself trip a rate limit. Reading what the last real request learned is both cheaper and
// truer.
//
// It is deliberately READ-ONLY. db.ProviderStateManager.GetProviderState creates a default
// row when one is missing, so using it here would let a GET request write to the database.
// That is exactly the kind of surprise a health endpoint must not have.
func HealthFromDatabase(database *sql.DB) providers.HealthFunc {
	return func(ctx context.Context, providerID string) provider.Health {
		if database == nil {
			return provider.Health{State: provider.HealthUnknown}
		}

		var state string
		var cooldownUntil, lastErrorMessage sql.NullString
		var consecutiveFailures sql.NullInt64

		err := database.QueryRowContext(ctx, `
			SELECT state, cooldown_until, last_error_message, consecutive_failures
			FROM provider_state WHERE provider_name = ?`, providerID,
		).Scan(&state, &cooldownUntil, &lastErrorMessage, &consecutiveFailures)

		if errors.Is(err, sql.ErrNoRows) {
			// Never called, so nothing is known. "unknown" is the honest answer; claiming
			// "healthy" would be a guess, and callers act on health.
			return provider.Health{State: provider.HealthUnknown}
		}
		if err != nil {
			// The database itself is unreachable. Report that rather than pretending
			// the provider is fine.
			return provider.Health{
				State:  provider.HealthUnknown,
				Reason: "provider state is unreadable: " + err.Error(),
			}
		}

		reason := strings.TrimSpace(lastErrorMessage.String)
		return provider.Health{
			State:  healthStateFromDB(state),
			Reason: reason,
		}
	}
}

// healthStateFromDB maps the persisted state vocabulary onto the provider contract.
//
// The two vocabularies are kept separate on purpose: the database records what happened,
// while the contract expresses what a caller should do about it.
func healthStateFromDB(state string) provider.HealthState {
	switch state {
	case db.ProviderStateHealthy:
		return provider.HealthHealthy
	case db.ProviderStateCoolingDown:
		return provider.HealthCoolingDown
	case db.ProviderStateAuthFailed:
		return provider.HealthAuthFailed
	case db.ProviderStateTesting:
		return provider.HealthDegraded
	default:
		return provider.HealthUnknown
	}
}
