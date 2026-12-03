package provider

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// --- test doubles -------------------------------------------------------------
//
// These live in _test.go deliberately: production code may not contain stubs.

type searchOnly struct {
	id       string
	priority int
}

func (s *searchOnly) Identity() Identity {
	return Identity{ID: s.id, Name: s.id, Version: "test", Kind: KindMetadata}
}
func (s *searchOnly) Capabilities() []Capability { return []Capability{CapSearch} }
func (s *searchOnly) Health(context.Context) Health {
	return Health{State: HealthHealthy}
}
func (s *searchOnly) Search(context.Context, Query) ([]Candidate, error) {
	return []Candidate{{ProviderID: s.id, Title: "x"}}, nil
}

// liar declares a capability it does not implement.
type liar struct{ id string }

func (l *liar) Identity() Identity {
	return Identity{ID: l.id, Name: l.id, Kind: KindMetadata}
}
func (l *liar) Capabilities() []Capability {
	return []Capability{CapSearch, CapDetails}
}
func (l *liar) Health(context.Context) Health { return Health{State: HealthHealthy} }
func (l *liar) Search(context.Context, Query) ([]Candidate, error) {
	return nil, nil
}

type fakeStore struct {
	mu       sync.Mutex
	settings map[string]Setting
	loadErr  error
	saveErr  error
	saves    int
}

func newFakeStore() *fakeStore { return &fakeStore{settings: map[string]Setting{}} }

func (f *fakeStore) LoadProviderSettings(context.Context) (map[string]Setting, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	out := make(map[string]Setting, len(f.settings))
	for k, v := range f.settings {
		out[k] = v
	}
	return out, nil
}

func (f *fakeStore) SaveProviderSetting(_ context.Context, id string, s Setting) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saves++
	cur := f.settings[id]
	if s.Enabled != nil {
		cur.Enabled = s.Enabled
	}
	if s.Priority != nil {
		cur.Priority = s.Priority
	}
	f.settings[id] = cur
	return nil
}

// --- registration validation --------------------------------------------------

func TestRegister_RejectsEmptyID(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.Register(&searchOnly{id: ""}); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("expected ErrNotRegistered for empty id, got %v", err)
	}
	if r.Len() != 0 {
		t.Fatalf("registry must stay empty, got %d", r.Len())
	}
}

func TestRegister_RejectsDuplicateID(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.Register(&searchOnly{id: "tmdb"}); err != nil {
		t.Fatalf("first registration: %v", err)
	}
	err := r.Register(&searchOnly{id: "tmdb"})
	if !errors.Is(err, ErrDuplicateProvider) {
		t.Fatalf("expected ErrDuplicateProvider, got %v", err)
	}
	if r.Len() != 1 {
		t.Fatalf("duplicate must not be added, len=%d", r.Len())
	}
}

// A provider that advertises a capability it cannot honour would fail in the middle of
// a scan. Registration must refuse it instead.
func TestRegister_RejectsDeclaredButUnimplementedCapability(t *testing.T) {
	r := NewRegistry(nil)
	err := r.Register(&liar{id: "liar"})
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("expected ErrNotImplemented, got %v", err)
	}
	if r.Len() != 0 {
		t.Fatalf("lying provider must not register, len=%d", r.Len())
	}
}

func TestRegister_RejectsUnknownCapability(t *testing.T) {
	r := NewRegistry(nil)
	err := r.Register(&bogusCap{id: "bogus"})
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("expected ErrNotImplemented for unknown capability, got %v", err)
	}
}

type bogusCap struct{ id string }

func (b *bogusCap) Identity() Identity {
	return Identity{ID: b.id, Name: b.id, Kind: KindMetadata}
}
func (b *bogusCap) Capabilities() []Capability { return []Capability{Capability("telepathy")} }
func (b *bogusCap) Health(context.Context) Health {
	return Health{State: HealthHealthy}
}

// --- selection ordering --------------------------------------------------------

func TestByCapability_OrdersByPriorityThenID(t *testing.T) {
	r := NewRegistry(nil)
	// Registered out of order on purpose.
	must(t, r.Register(&searchOnly{id: "zeta"}, WithPriority(10)))
	must(t, r.Register(&searchOnly{id: "alpha"}, WithPriority(10)))
	must(t, r.Register(&searchOnly{id: "beta"}, WithPriority(1)))

	var got []string
	for _, p := range r.ByCapability(CapSearch) {
		got = append(got, p.Identity().ID)
	}
	want := []string{"beta", "alpha", "zeta"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("selection order = %v, want %v", got, want)
	}
}

// Determinism matters: same configuration must produce the same call sequence, which the
// enrichment fallback chain depends on.
func TestByCapability_IsDeterministicAcrossCalls(t *testing.T) {
	r := NewRegistry(nil)
	for _, id := range []string{"c", "a", "b", "e", "d"} {
		must(t, r.Register(&searchOnly{id: id}, WithPriority(5)))
	}
	first := ids(r.ByCapability(CapSearch))
	for i := 0; i < 20; i++ {
		if got := ids(r.ByCapability(CapSearch)); fmt.Sprint(got) != fmt.Sprint(first) {
			t.Fatalf("iteration %d returned %v, want %v", i, got, first)
		}
	}
}

func ids(ps []Provider) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Identity().ID
	}
	return out
}

// --- enable / disable ----------------------------------------------------------

func TestSetEnabled_RemovesFromSelectionButStaysListed(t *testing.T) {
	r := NewRegistry(nil)
	must(t, r.Register(&searchOnly{id: "tmdb"}))
	must(t, r.Register(&searchOnly{id: "omdb"}))

	if err := r.SetEnabled(context.Background(), "tmdb", false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}

	selected := ids(r.ByCapability(CapSearch))
	if len(selected) != 1 || selected[0] != "omdb" {
		t.Fatalf("selection = %v, want [omdb]", selected)
	}

	// Still visible, so an operator can see it exists and why it is off.
	views := r.List(context.Background())
	if len(views) != 2 {
		t.Fatalf("List must include disabled providers, got %d", len(views))
	}
	var tmdb *View
	for i := range views {
		if views[i].ID == "tmdb" {
			tmdb = &views[i]
		}
	}
	if tmdb == nil || tmdb.Enabled {
		t.Fatalf("tmdb should be listed as disabled, got %+v", tmdb)
	}
}

// Enabled and Health are separate facts: a disabled provider with rejected credentials
// must show both, not hide one behind the other.
func TestView_DisabledProviderStillReportsItsOwnHealth(t *testing.T) {
	r := NewRegistry(nil)
	must(t, r.Register(&sickProvider{id: "simkl"}, WithEnabled(false)))

	v, ok := r.Get(context.Background(), "simkl")
	if !ok {
		t.Fatal("provider missing")
	}
	if v.Enabled {
		t.Fatal("expected disabled")
	}
	if v.Health.State != HealthAuthFailed || v.Health.Reason == "" {
		t.Fatalf("expected auth_failed with a reason, got %+v", v.Health)
	}
}

type sickProvider struct{ id string }

func (s *sickProvider) Identity() Identity {
	return Identity{ID: s.id, Name: s.id, Kind: KindAvailability}
}
func (s *sickProvider) Capabilities() []Capability { return []Capability{CapAvailability} }
func (s *sickProvider) Health(context.Context) Health {
	return Health{State: HealthAuthFailed, Reason: "client_id_failed: set simkl.client_id"}
}
func (s *sickProvider) Availability(context.Context, Ref) ([]Availability, error) {
	return nil, nil
}

// --- persistence ---------------------------------------------------------------

func TestSetEnabled_PersistsAndSurvivesReload(t *testing.T) {
	store := newFakeStore()
	ctx := context.Background()

	r := NewRegistry(store)
	must(t, r.Register(&searchOnly{id: "trakt"}))
	must(t, r.SetEnabled(ctx, "trakt", false))

	// A fresh process: register, then load.
	r2 := NewRegistry(store)
	must(t, r2.Register(&searchOnly{id: "trakt"}))
	must(t, r2.Load(ctx))

	v, _ := r2.Get(ctx, "trakt")
	if v.Enabled {
		t.Fatal("disabled state did not survive reload")
	}
}

// If the store rejects the write, memory must not change — otherwise the running config
// disagrees with what a restart will produce.
func TestSetEnabled_StoreFailureLeavesMemoryUntouched(t *testing.T) {
	store := newFakeStore()
	store.saveErr = errors.New("disk full")
	r := NewRegistry(store)
	must(t, r.Register(&searchOnly{id: "trakt"}))

	if err := r.SetEnabled(context.Background(), "trakt", false); err == nil {
		t.Fatal("expected the store error to surface")
	}
	v, _ := r.Get(context.Background(), "trakt")
	if !v.Enabled {
		t.Fatal("memory changed despite a failed persist")
	}
}

func TestLoad_IgnoresUnknownProviderIDs(t *testing.T) {
	store := newFakeStore()
	enabled := false
	priority := 3
	// A provider that no longer exists in this build.
	store.settings["retired"] = Setting{Enabled: &enabled, Priority: &priority}

	r := NewRegistry(store)
	must(t, r.Register(&searchOnly{id: "tmdb"}))
	if err := r.Load(context.Background()); err != nil {
		t.Fatalf("Load must tolerate unknown ids, got %v", err)
	}
	if r.Len() != 1 {
		t.Fatalf("unexpected registry size %d", r.Len())
	}
}

func TestLoad_PropagatesStoreError(t *testing.T) {
	store := newFakeStore()
	store.loadErr = errors.New("unreadable")
	r := NewRegistry(store)
	if err := r.Load(context.Background()); err == nil {
		t.Fatal("expected load error to propagate")
	}
}

func TestSetPriority_PersistsAndReorders(t *testing.T) {
	store := newFakeStore()
	r := NewRegistry(store)
	must(t, r.Register(&searchOnly{id: "a"}, WithPriority(1)))
	must(t, r.Register(&searchOnly{id: "b"}, WithPriority(2)))

	if got := ids(r.ByCapability(CapSearch)); fmt.Sprint(got) != "[a b]" {
		t.Fatalf("initial order %v", got)
	}
	must(t, r.SetPriority(context.Background(), "b", 0))
	if got := ids(r.ByCapability(CapSearch)); fmt.Sprint(got) != "[b a]" {
		t.Fatalf("after priority change %v, want [b a]", got)
	}
}

// --- capability helpers --------------------------------------------------------

func TestEnsureCapability(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.EnsureCapability(CapSearch); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("empty registry must report ErrNoProvider, got %v", err)
	}
	must(t, r.Register(&searchOnly{id: "tmdb"}))
	if err := r.EnsureCapability(CapSearch); err != nil {
		t.Fatalf("expected capability satisfied, got %v", err)
	}
	// Disabling the only provider removes the capability.
	must(t, r.SetEnabled(context.Background(), "tmdb", false))
	if err := r.EnsureCapability(CapSearch); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("expected ErrNoProvider after disabling, got %v", err)
	}
}

func TestSetEnabled_UnknownProvider(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.SetEnabled(context.Background(), "nope", true); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("expected ErrNotRegistered, got %v", err)
	}
}

// --- concurrency ----------------------------------------------------------------

// The registry is read on every enrichment call and written by admin actions, so it must
// be race-free under simultaneous use. Run with -race.
func TestRegistry_ConcurrentRegisterEnableAndSelect(t *testing.T) {
	r := NewRegistry(nil)
	var wg sync.WaitGroup

	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = r.Register(&searchOnly{id: fmt.Sprintf("p%02d", n)}, WithPriority(n%3))
		}(i)
	}
	wg.Wait()

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for k := 0; k < 50; k++ {
				_ = r.SetEnabled(context.Background(), fmt.Sprintf("p%02d", n), k%2 == 0)
				_ = r.ByCapability(CapSearch)
				_ = r.List(context.Background())
			}
		}(i)
	}
	wg.Wait()

	if r.Len() != 24 {
		t.Fatalf("expected 24 providers, got %d", r.Len())
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Lookup must ignore enablement: administrative code asks "does this work?", which is a
// different question from "may a scan call it?".
func TestLookup_ReturnsDisabledProviders(t *testing.T) {
	r := NewRegistry(nil)
	must(t, r.Register(&searchOnly{id: "simkl"}, WithEnabled(false)))

	p, ok := r.Lookup("simkl")
	if !ok || p == nil {
		t.Fatal("Lookup must return a disabled provider")
	}
	if p.Identity().ID != "simkl" {
		t.Fatalf("Lookup returned %q", p.Identity().ID)
	}
	// ByCapability must still exclude it, so the scan never calls it.
	for _, candidate := range r.ByCapability(CapSearch) {
		if candidate.Identity().ID == "simkl" {
			t.Fatal("ByCapability must not return a disabled provider")
		}
	}

	if _, ok := r.Lookup("absent"); ok {
		t.Fatal("Lookup must report an unknown id")
	}
}
