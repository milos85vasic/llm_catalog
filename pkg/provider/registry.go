package provider

import (
	"context"
	"sort"
	"sync"
)

// Source marks how a provider came to be registered.
const (
	SourceBuiltin  = "builtin"
	SourceExternal = "external"
)

// Setting is a persisted operator override. Nil fields mean "no override here".
type Setting struct {
	Enabled  *bool
	Priority *int
}

// Store persists operator overrides so a choice survives a restart.
//
// The registry writes through to the store: a change that cannot be persisted is
// reported as an error and leaves memory untouched, so the running configuration never
// disagrees with the stored one.
type Store interface {
	LoadProviderSettings(ctx context.Context) (map[string]Setting, error)
	SaveProviderSetting(ctx context.Context, providerID string, setting Setting) error
}

// Option customises a registration.
type Option func(*entry)

// WithPriority sets the selection priority (lower runs first).
func WithPriority(p int) Option { return func(e *entry) { e.priority = p } }

// WithEnabled sets the initial enabled state.
func WithEnabled(enabled bool) Option { return func(e *entry) { e.enabled = enabled } }

// WithSource records where the provider came from.
func WithSource(source string) Option { return func(e *entry) { e.source = source } }

type entry struct {
	provider Provider
	enabled  bool
	priority int
	source   string
}

// View is the inspectable description of a registered provider.
//
// Enabled is the operator switch; Health is the provider's own report. They are kept
// separate on purpose: a disabled provider with rejected credentials must show both
// facts, not have one conceal the other.
type View struct {
	ID           string
	Name         string
	Version      string
	Kind         Kind
	Capabilities []Capability
	Enabled      bool
	Priority     int
	Source       string
	Health       Health
}

// Registry is the single seam between callers and provider implementations: callers
// ask for a capability, never for a vendor. See pkg/provider/provider.go for the
// contracts it holds and docs/providers/architecture.md for how the pieces fit.
// Registry holds the providers the system may use.
//
// It knows identity, capabilities, priority and enablement — nothing about how any
// provider does its job. It is safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]*entry
	store   Store
}

// NewRegistry returns an empty registry. store may be nil for an in-memory registry.
func NewRegistry(store Store) *Registry {
	return &Registry{entries: make(map[string]*entry), store: store}
}

// Register adds a provider.
//
// It rejects, as hard errors: an empty id, a duplicate id, an unknown capability, and a
// capability that the provider does not actually implement. A provider that lies about
// what it can do would fail deep inside a scan, so the lie is refused at the door.
func (r *Registry) Register(p Provider, opts ...Option) error {
	if p == nil {
		return ErrNotRegistered
	}
	id := p.Identity()
	if id.ID == "" {
		return ErrNotRegistered
	}

	caps := p.Capabilities()
	for _, c := range caps {
		if !c.Valid() {
			return &NotImplementedError{ID: id.ID, Capability: c}
		}
		if !Implements(p, c) {
			return &NotImplementedError{ID: id.ID, Capability: c}
		}
	}

	e := &entry{provider: p, enabled: true, source: SourceBuiltin}
	for _, o := range opts {
		o(e)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.entries[id.ID]; ok {
		return &DuplicateError{
			ID:       id.ID,
			Existing: existing.provider.Identity().Name,
			Incoming: id.Name,
		}
	}
	r.entries[id.ID] = e
	return nil
}

// Len reports how many providers are registered.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.entries)
}

// ids returns registered ids in sorted order, for deterministic tie-breaking.
func (r *Registry) sortedIDs() []string {
	ids := make([]string, 0, len(r.entries))
	for id := range r.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// List returns every registered provider, enabled or not, ordered by priority then id.
func (r *Registry) List(ctx context.Context) []View {
	r.mu.RLock()
	ids := r.sortedIDs()
	views := make([]View, 0, len(ids))
	providers := make([]Provider, 0, len(ids))
	for _, id := range ids {
		e := r.entries[id]
		// Snapshot while the lock is held: enabled/priority are mutated by update().
		views = append(views, e.snapshot())
		providers = append(providers, e.provider)
	}
	r.mu.RUnlock()

	// Health is asked for outside the lock: it belongs to the provider and may do I/O.
	for i := range views {
		views[i].Health = providers[i].Health(ctx)
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].Priority != views[j].Priority {
			return views[i].Priority < views[j].Priority
		}
		return views[i].ID < views[j].ID
	})
	return views
}

// Get returns one provider's view.
func (r *Registry) Get(ctx context.Context, id string) (View, bool) {
	r.mu.RLock()
	e, ok := r.entries[id]
	if !ok {
		r.mu.RUnlock()
		return View{}, false
	}
	v := e.snapshot()
	r.mu.RUnlock()

	v.Health = e.provider.Health(ctx)
	return v, true
}

// snapshot copies an entry's mutable state. It must be called with r.mu held for reading:
// enabled and priority are written by update() under the write lock.
func (e *entry) snapshot() View {
	id := e.provider.Identity()
	caps := e.provider.Capabilities()
	if caps == nil {
		caps = []Capability{}
	}
	return View{
		ID:           id.ID,
		Name:         id.Name,
		Version:      id.Version,
		Kind:         id.Kind,
		Capabilities: caps,
		Enabled:      e.enabled,
		Priority:     e.priority,
		Source:       e.source,
	}
}

// ByCapability returns the enabled providers implementing c, in call order.
//
// Ordering is priority ascending, then id ascending, so two runs with the same
// configuration call providers in exactly the same sequence.
func (r *Registry) ByCapability(c Capability) []Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()

	type candidate struct {
		id       string
		priority int
		p        Provider
	}
	var chosen []candidate
	for id, e := range r.entries {
		if !e.enabled {
			continue
		}
		for _, have := range e.provider.Capabilities() {
			if have == c {
				chosen = append(chosen, candidate{id: id, priority: e.priority, p: e.provider})
				break
			}
		}
	}
	sort.Slice(chosen, func(i, j int) bool {
		if chosen[i].priority != chosen[j].priority {
			return chosen[i].priority < chosen[j].priority
		}
		return chosen[i].id < chosen[j].id
	})

	out := make([]Provider, len(chosen))
	for i, c := range chosen {
		out[i] = c.p
	}
	return out
}

// EnsureCapability reports whether any enabled provider can perform c.
func (r *Registry) EnsureCapability(c Capability) error {
	if len(r.ByCapability(c)) > 0 {
		return nil
	}
	return &NoProviderError{Capability: c, Registered: r.Len(), Enabled: r.Len()}
}

// Lookup returns a provider implementation by id, whether or not it is enabled.
//
// ByCapability deliberately hides disabled providers so they are never called during a
// scan. Administrative paths need the opposite: an operator asking "does this provider
// work?" must be able to reach one that is switched off, which is the state every newly
// added provider starts in.
func (r *Registry) Lookup(id string) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[id]
	if !ok {
		return nil, false
	}
	return e.provider, true
}

// SetEnabled turns a provider on or off and persists the choice.
func (r *Registry) SetEnabled(ctx context.Context, id string, enabled bool) error {
	return r.update(ctx, id, Setting{Enabled: &enabled})
}

// SetPriority changes a provider's selection priority and persists it.
func (r *Registry) SetPriority(ctx context.Context, id string, priority int) error {
	return r.update(ctx, id, Setting{Priority: &priority})
}

func (r *Registry) update(ctx context.Context, id string, s Setting) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	e, ok := r.entries[id]
	if !ok {
		return ErrNotRegistered
	}
	// Persist first: if the store rejects the write, memory must not diverge from disk.
	if r.store != nil {
		if err := r.store.SaveProviderSetting(ctx, id, s); err != nil {
			return err
		}
	}
	if s.Enabled != nil {
		e.enabled = *s.Enabled
	}
	if s.Priority != nil {
		e.priority = *s.Priority
	}
	return nil
}

// Load applies persisted overrides over the registered defaults.
//
// Unknown ids in the store are ignored rather than treated as errors: a provider may
// have been removed from the build, and that must not stop the service from starting.
func (r *Registry) Load(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	settings, err := r.store.LoadProviderSettings(ctx)
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for id, s := range settings {
		e, ok := r.entries[id]
		if !ok {
			continue
		}
		if s.Enabled != nil {
			e.enabled = *s.Enabled
		}
		if s.Priority != nil {
			e.priority = *s.Priority
		}
	}
	return nil
}
