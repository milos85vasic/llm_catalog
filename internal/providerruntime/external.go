package providerruntime

// This file is where a configured socket becomes a provider the registry can select.
//
// pkg/plugin can already speak the wire protocol, but a provider that is never registered
// can never be called: the registry is the only path enrichment, the API and
// `catalog providers` take. Loading is therefore the seam that makes the protocol usable,
// and it is deliberately the same seam the built-ins use, so an external provider inherits
// priority ordering, the enable switch, health reporting and the enrichment gate instead of
// growing a parallel code path that could disagree with them.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"llm-catalog/internal/config"
	"llm-catalog/pkg/plugin"
	"llm-catalog/pkg/provider"
)

// DefaultExternalTimeout bounds one complete exchange with an external provider, and is
// therefore also the startup budget for loading it.
//
// Two things must not be unbounded. The startup describe: a forked provider may accept a
// connection and never answer, and startup must not wait for it (spec NFR-002). Every later
// call: a wedged provider must be blamed for its own delay rather than stall a scan
// (spec NFR-001). A local socket round trip costs microseconds, so five seconds is generous
// for a provider doing real work behind it while keeping both failures cheap.
const DefaultExternalTimeout = 5 * time.Second

// ExternalOption customises how external providers are loaded.
type ExternalOption func(*externalLoader)

// WithExternalTimeout replaces the per-provider budget.
//
// A non-positive value is ignored rather than applied: a zero timeout would mark every
// provider unusable and the report would read as a provider fault when the mistake is in the
// caller.
func WithExternalTimeout(d time.Duration) ExternalOption {
	return func(l *externalLoader) {
		if d > 0 {
			l.timeout = d
		}
	}
}

// externalLoader carries the settings shared by every provider in one load pass.
type externalLoader struct {
	timeout time.Duration
}

// newExternalLoader applies opts over the documented defaults.
func newExternalLoader(opts []ExternalOption) externalLoader {
	l := externalLoader{timeout: DefaultExternalTimeout}
	for _, o := range opts {
		if o != nil {
			o(&l)
		}
	}
	return l
}

// RegisterExternal loads every provider the configuration lists under external_providers into
// dst, registering each with source "external".
//
// Three properties matter more than startup speed:
//
//   - A provider that cannot be loaded does NOT fail the call. It is registered as an
//     unusable entry carrying the reason (see unusableProvider): skipping it would hide the
//     misconfiguration and leave the operator with a provider list that silently disagreed
//     with their configuration.
//   - Nothing here can run unbounded, so a provider that never answers delays startup by at
//     most its budget instead of hanging it (see DefaultExternalTimeout).
//   - A duplicate id is the one failure that IS returned, because two providers claiming one
//     identity is the one condition no ordering can resolve honestly (spec FR-009, T015).
//
// Configured enablement and priority are only the starting state: the caller's subsequent
// (*provider.Registry).Load applies the operator's persisted overrides on top, which is how a
// provider disabled through the API survives a restart.
//
// A nil or empty section is a no-op, which is what keeps this an additive change for
// deployments that configure no external providers.
func RegisterExternal(ctx context.Context, dst *provider.Registry, cfg *config.Config, opts ...ExternalOption) error {
	if dst == nil {
		return errors.New("providerruntime: loading external providers requires a destination registry")
	}
	if cfg == nil || len(cfg.ExternalProviders) == 0 {
		return nil
	}

	loader := newExternalLoader(opts)
	for i, entry := range cfg.ExternalProviders {
		// Cancellation is honoured between providers: a shutdown that arrives mid-load stops
		// the pass instead of dialling the remaining sockets. It is reported as an error, not
		// turned into unusable entries, because nothing is wrong with those providers.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("providerruntime: loading external providers: %w", err)
		}
		if err := loader.registerOne(ctx, dst, i, entry); err != nil {
			return err
		}
	}
	return nil
}

// registerOne loads one configured provider and registers it, converting a load failure into
// an unusable registration. Only a duplicate id is returned as an error.
func (l externalLoader) registerOne(ctx context.Context, dst *provider.Registry, index int, entry config.ExternalProvider) error {
	// Cancellation is not this provider's fault, so it is reported rather than converted into
	// an unusable entry: RegisterExternal documents the same contract for the pass as a whole.
	// Checking before the dial also means a shutdown does not wait on a socket that may hang.
	if err := ctx.Err(); err != nil {
		return err
	}

	loaded, loadErr := l.load(index, entry)

	var p provider.Provider
	if loadErr != nil {
		// The operator named this provider, so it must appear in the list with the cause
		// attached. The log line and the registry entry are the same fact, one for the log
		// and one for GET /api/v1/providers.
		slog.Warn("external provider is unusable",
			"provider", entry.ID, "socket", entry.Socket, "reason", loadErr)
		p = unusableProvider{id: entry.ID, reason: loadErr.Error()}
	} else {
		p = loaded
	}

	if err := dst.Register(p,
		provider.WithSource(provider.SourceExternal),
		provider.WithPriority(effectivePriority(entry)),
		provider.WithEnabled(entry.EnabledOrDefault()),
	); err != nil {
		// Not swallowed and not retried: the registry's error already names both sides, and
		// this wrapper adds which configuration entry produced the collision. Startup failing
		// loudly is the correct outcome — the alternative is one of two providers silently
		// shadowing the other.
		return fmt.Errorf("providerruntime: registering external provider %q from external_providers[%d] (socket %q): %w",
			entry.ID, index, entry.Socket, err)
	}
	return nil
}

// effectivePriority resolves the documented "zero means unset" rule at load time.
//
// The configuration layer already substitutes DefaultExternalPriority for an omitted priority,
// but this loader must not assume its caller came through it: a Config built in code (a test, an
// embedded deployment, a future caller) would otherwise register the provider at priority 0 and
// silently pre-empt every built-in — the exact outcome the default exists to prevent. Applying
// the rule here as well means the ordering guarantee holds for the value this function is
// actually handed, not for the value the config layer was supposed to have produced. The cost is
// that a priority of 0 cannot be expressed; use 1 for the front of the queue.
func effectivePriority(entry config.ExternalProvider) int {
	if entry.Priority == 0 {
		return config.DefaultExternalPriority
	}
	return entry.Priority
}

// load dials one provider, fetches its manifest over the real protocol, and validates that the
// manifest describes something this service can actually call.
//
// Everything that can be known before registration is decided here, so an unusable provider is
// refused at load rather than failing at its first call (spec edge case: a capability declared
// but not carried by the protocol must be rejected at load).
func (l externalLoader) load(index int, entry config.ExternalProvider) (*plugin.Client, error) {
	where := fmt.Sprintf("external_providers[%d] (%s) at socket %q", index, entry.ID, entry.Socket)

	// plugin.NewClient performs the describe itself, bounded by the client timeout: a socket
	// nobody is listening on, or a peer that accepts and never answers, fails here instead of
	// blocking startup. Its error already names the socket and the failing step.
	client, err := plugin.NewClient(entry.Socket, plugin.WithTimeout(l.timeout))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	if err := validateClient(client, where); err != nil {
		return nil, err
	}

	// The configured id is the registry key, the API id and the key for persisted overrides;
	// the manifest id is what the provider calls itself. Letting the two differ would give one
	// provider two names, so the mismatch is refused with both values rather than resolved by
	// preferring one of them.
	if declared := client.Identity().ID; declared != entry.ID {
		return nil, fmt.Errorf("%s: the provider's manifest declares id %q but this configuration entry names it %q; make them equal, because the configured id is what the provider list and the persisted enable/priority overrides are keyed by", where, declared, entry.ID)
	}
	return client, nil
}

// validateClient checks that the client can honour every capability its manifest declares.
//
// The manifest's own fields (protocol version, id, name, version, kind, capability vocabulary)
// were already rejected by plugin.NewClient/Manifest.Validate, whose error is wrapped in the
// caller's message and so still names this socket. What is checked here is the pairing of that
// promise with this transport: a declared capability with no v1 method behind it would pass
// validation and then fail on every call. The registry repeats the implementation check when a
// provider is registered, but its error names the registry rather than the socket the operator
// can go and fix, and by then the provider object already exists; checking here keeps the
// message actionable and the failure early.
func validateClient(client *plugin.Client, where string) error {
	if strings.TrimSpace(client.Identity().ID) == "" {
		return fmt.Errorf("%s: the manifest arrived without an id, so the provider cannot be registered under a stable name", where)
	}
	for _, capability := range client.Capabilities() {
		if !capability.Valid() {
			return fmt.Errorf("%s: the manifest declares capability %q, which this service does not know", where, capability)
		}
		if !provider.Implements(client, capability) {
			return fmt.Errorf("%s: the manifest declares capability %q but this protocol client has no v1 method to serve it, so every call would fail; remove the capability from the provider's describe response or implement it in a protocol version that carries it", where, capability)
		}
	}
	return nil
}

// unusableProvider stands in for a configured external provider that could not be loaded.
//
// It is registered rather than skipped for a specific reason: a skipped provider disappears
// from GET /api/v1/providers, so an operator who mistyped a socket path sees the provider they
// configured simply absent and has nothing to act on. What they get instead is an entry with
// the configured id, source "external", an empty capability set, and the load failure as its
// health reason — the same reason that was logged, worded for a human.
//
// An empty capability set is the honest answer, not a shortcut: the manifest never arrived, so
// nothing is known about what this provider can do. It also means no scan can select it,
// because capability selection (registry.ByCapability) is the only way a provider is reached.
type unusableProvider struct {
	id     string
	reason string
}

// Identity reports the configured id. Name falls back to that id because the manifest — the
// only other source of a display name — never arrived; showing the operator's own key is
// truthful, while inventing a prettier name would not be. Kind is left empty for the same
// reason: which of metadata, availability, artwork or llm this provider is was in the manifest,
// and guessing it would put a wrong label on an entry an operator is trying to diagnose.
func (p unusableProvider) Identity() provider.Identity {
	return provider.Identity{ID: p.id, Name: p.id}
}

// Capabilities is deliberately empty: a guessed capability would let a scan route real work to
// a provider that is not there, which is the expensive direction to be wrong in.
func (p unusableProvider) Capabilities() []provider.Capability { return []provider.Capability{} }

// Health reports the load failure, every time it is asked.
//
// The state is HealthUnavailable, which exists for exactly this case. It is not
// HealthDisabled: the operator may well have switched this provider on, and reporting
// "disabled" would hide that the fault is ours to fix rather than theirs to toggle. The
// specifics live in Reason, which callers display verbatim and never invent.
func (p unusableProvider) Health(context.Context) provider.Health {
	return provider.Health{State: provider.HealthUnavailable, Reason: p.reason}
}
