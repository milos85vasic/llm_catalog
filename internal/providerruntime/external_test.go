package providerruntime_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-catalog/internal/config"
	"llm-catalog/internal/providerruntime"
	"llm-catalog/internal/providers"
	"llm-catalog/pkg/plugin"
	"llm-catalog/pkg/provider"
)

// shortSocketPath returns a socket path that fits in the AF_UNIX limit (about 108 bytes) and is
// removed when the test ends. t.TempDir() embeds the full test name, which can overflow that
// limit and turn a working test into a confusing "invalid argument" from Listen.
func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "llmcat")
	if err != nil {
		t.Fatalf("create socket directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "provider.sock")
}

// servePlugin hosts impl on a real Unix socket through the plugin reference server and returns
// the socket path.
//
// Nothing about the protocol is mocked: registration talks to a live peer over a live socket, so
// a passing test says something about wire compatibility rather than about an interface the test
// itself invented.
func servePlugin(t *testing.T, impl plugin.Impl) string {
	t.Helper()

	socket := shortSocketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", socket, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- plugin.Serve(ctx, listener, impl) }()

	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("plugin.Serve on %s returned %v", socket, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("plugin.Serve on %s did not stop after cancellation", socket)
		}
	})
	return socket
}

// testPluginImpl is the implementation the reference server hosts in these tests: a metadata
// provider that answers describe, health, search and details.
type testPluginImpl struct {
	manifest plugin.Manifest
	search   []provider.Candidate
}

// Describe implements plugin.Impl.
func (i testPluginImpl) Describe() plugin.Manifest { return i.manifest }

// Health implements plugin.Impl.
func (i testPluginImpl) Health(context.Context) provider.Health {
	return provider.Health{State: provider.HealthHealthy}
}

// Search implements plugin.Impl.
func (i testPluginImpl) Search(context.Context, provider.Query) ([]provider.Candidate, error) {
	return i.search, nil
}

// Details implements plugin.Impl.
func (i testPluginImpl) Details(context.Context, provider.Ref) (*provider.Record, error) {
	return nil, plugin.ErrNotFound
}

// Availability implements plugin.Impl.
func (i testPluginImpl) Availability(context.Context, provider.Ref) ([]provider.Availability, error) {
	return nil, plugin.ErrNotFound
}

// Artwork implements plugin.Impl.
func (i testPluginImpl) Artwork(context.Context, provider.Ref) ([]provider.Artwork, error) {
	return nil, plugin.ErrNotFound
}

// manifestFor builds the manifest a test provider declares.
func manifestFor(id string, capabilities ...string) plugin.Manifest {
	return plugin.Manifest{
		ID:           id,
		Name:         "Community " + id,
		Version:      "1.0.0",
		Kind:         string(provider.KindMetadata),
		Capabilities: capabilities,
		Protocol:     plugin.ProtocolVersion,
	}
}

// serveRawDescribe accepts connections and answers every request with a fixed result body,
// ignoring the method.
//
// It exists because the reference server refuses to host an invalid manifest — correctly — so a
// deliberately broken peer is the only way to test the loader's refusal of one. It speaks the
// real framing (newline-delimited JSON, echoed request id), so what the client rejects is the
// manifest, not the transport.
func serveRawDescribe(t *testing.T, result string) string {
	t.Helper()

	socket := shortSocketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", socket, err)
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var req plugin.Request
				if err := json.Unmarshal(line, &req); err != nil {
					return
				}
				out, err := json.Marshal(plugin.Response{ID: req.ID, Result: json.RawMessage(result)})
				if err != nil {
					return
				}
				_, _ = c.Write(append(out, '\n'))
			}(conn)
		}
	}()

	t.Cleanup(func() {
		_ = listener.Close()
		<-stopped
	})
	return socket
}

// serveSilentPeer accepts connections and never answers, which is what a forked provider that
// wedged before completing its handshake looks like.
func serveSilentPeer(t *testing.T) string {
	t.Helper()

	socket := shortSocketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", socket, err)
	}

	var (
		mu   sync.Mutex
		held []net.Conn
		done = make(chan struct{})
	)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
			select {
			case <-done:
				return
			default:
			}
		}
	}()

	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		mu.Lock()
		for _, c := range held {
			_ = c.Close()
		}
		mu.Unlock()
		<-stopped
	})
	return socket
}

// fakeSettingsStore is an in-memory provider.Store: it stands in for the database so a test can
// seed an operator override and prove the loader's configured defaults are only a starting point.
type fakeSettingsStore struct {
	mu       sync.Mutex
	settings map[string]provider.Setting
}

// LoadProviderSettings implements provider.Store.
func (s *fakeSettingsStore) LoadProviderSettings(context.Context) (map[string]provider.Setting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]provider.Setting, len(s.settings))
	for id, setting := range s.settings {
		out[id] = setting
	}
	return out, nil
}

// SaveProviderSetting implements provider.Store.
func (s *fakeSettingsStore) SaveProviderSetting(_ context.Context, id string, setting provider.Setting) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings == nil {
		s.settings = make(map[string]provider.Setting)
	}
	s.settings[id] = setting
	return nil
}

// boolPtr is the enabled-flag constructor; the config uses a pointer so "absent" and "false"
// stay distinguishable.
func boolPtr(v bool) *bool { return &v }

// TestRegisterExternalRegistersLiveProvider is the test this feature exists for: a configured
// socket becomes a registry entry with source "external", the capabilities from its manifest,
// and it is reachable and callable through the registry exactly like a built-in.
func TestRegisterExternalRegistersLiveProvider(t *testing.T) {
	socket := servePlugin(t, testPluginImpl{
		manifest: manifestFor("community", "search", "details"),
		search:   []provider.Candidate{{ProviderID: "community", ProviderName: "Community", Title: "The Matrix", Year: 1999}},
	})

	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{
		{ID: "community", Socket: socket, Priority: 15},
	}}
	registry := provider.NewRegistry(nil)
	ctx := context.Background()

	if err := providerruntime.RegisterExternal(ctx, registry, cfg); err != nil {
		t.Fatalf("RegisterExternal: %v", err)
	}

	views := registry.List(ctx)
	if len(views) != 1 {
		t.Fatalf("registered providers = %d, want 1", len(views))
	}
	view := views[0]
	if view.ID != "community" {
		t.Errorf("id = %q, want %q", view.ID, "community")
	}
	if view.Source != provider.SourceExternal {
		t.Errorf("source = %q, want %q", view.Source, provider.SourceExternal)
	}
	if view.Priority != 15 {
		t.Errorf("priority = %d, want the configured 15", view.Priority)
	}
	if !view.Enabled {
		t.Error("a provider configured without an enabled flag must be enabled")
	}
	if got, want := strings.Join(capabilityStrings(view.Capabilities), ","), "search,details"; got != want {
		t.Errorf("capabilities = %q, want %q (the manifest's, in declared order)", got, want)
	}
	// Health is fetched over the socket by List, so a healthy state here is the live peer
	// answering, not a default.
	if view.Health.State != provider.HealthHealthy {
		t.Errorf("health state = %q (reason %q), want %q", view.Health.State, view.Health.Reason, provider.HealthHealthy)
	}

	// The entry is what the API shows; the call is what proves the wire works. Both are
	// asserted, because a registry entry alone could be produced without a working transport.
	searchers := registry.ByCapability(provider.CapSearch)
	if len(searchers) != 1 {
		t.Fatalf("providers offering search = %d, want 1", len(searchers))
	}
	candidates, err := searchers[0].(provider.Searcher).Search(ctx, provider.Query{Title: "matrix"})
	if err != nil {
		t.Fatalf("Search through the registered provider: %v", err)
	}
	if len(candidates) != 1 || candidates[0].Title != "The Matrix" {
		t.Fatalf("candidates = %+v, want the one the live peer answers with", candidates)
	}
}

// TestRegisterDefaultsLoadsExternalProviderAlongsideBuiltins proves the startup path itself, not
// just the loader: both entry points of the service build their registry through
// RegisterDefaults, so a configured socket must arrive there too, inherit priority ordering
// against the built-ins, and be selected in the documented order (spec FR-002/FR-004).
func TestRegisterDefaultsLoadsExternalProviderAlongsideBuiltins(t *testing.T) {
	socket := servePlugin(t, testPluginImpl{manifest: manifestFor("community", "search")})

	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	cfg.ExternalProviders = []config.ExternalProvider{{ID: "community", Socket: socket}}

	registry := provider.NewRegistry(nil)
	ctx := context.Background()
	if err := providerruntime.RegisterDefaults(ctx, registry, cfg, nil); err != nil {
		t.Fatalf("RegisterDefaults with a live external provider: %v", err)
	}

	views := registry.List(ctx)
	if len(views) != len(defaultPriorities)+1 {
		t.Fatalf("registered providers = %d, want the %d built-ins plus one external", len(views), len(defaultPriorities))
	}
	var external provider.View
	for _, view := range views {
		if view.ID == "community" {
			external = view
		}
	}
	if external.Source != provider.SourceExternal {
		t.Fatalf("community source = %q, want %q", external.Source, provider.SourceExternal)
	}
	if external.Priority != config.DefaultExternalPriority {
		t.Errorf("priority = %d, want the defaulted %d", external.Priority, config.DefaultExternalPriority)
	}

	// The call order is the behavioural claim: the built-in metadata providers run first (their
	// priorities are lower), the external one is last of the metadata providers. If the external
	// provider had been given a special path of its own, this ordering would not hold.
	var searchOrder []string
	for _, p := range registry.ByCapability(provider.CapSearch) {
		searchOrder = append(searchOrder, p.Identity().ID)
	}
	if len(searchOrder) < 2 {
		t.Fatalf("search call order = %v, want the built-in TMDB and the external provider", searchOrder)
	}
	if searchOrder[0] != providers.ProviderTMDB {
		t.Errorf("first provider called for search = %q, want the built-in %q at priority %d", searchOrder[0], providers.ProviderTMDB, providers.PriorityTMDB)
	}
	if last := searchOrder[len(searchOrder)-1]; last != "community" {
		t.Errorf("last provider called for search = %q, want the external %q (the default priority runs after the built-ins); order was %v", last, "community", searchOrder)
	}
}

// TestRegisterDefaultsKeepsBuiltinsWhenExternalSocketIsMissing is the failure-isolation test
// (spec user story 1, scenario 4; task T016): a configured provider whose socket does not exist
// must leave startup successful, appear as unusable with an actionable reason, and change
// nothing about the built-ins.
func TestRegisterDefaultsKeepsBuiltinsWhenExternalSocketIsMissing(t *testing.T) {
	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	// A short path in a directory that exists and holds no socket, so the failure is the one
	// under test — nothing is listening there — not a path-length artefact of the test's own
	// temporary directory.
	missing := shortSocketPath(t)
	cfg.ExternalProviders = []config.ExternalProvider{{ID: "ghost", Socket: missing}}

	registry := provider.NewRegistry(nil)
	ctx := context.Background()
	if err := providerruntime.RegisterDefaults(ctx, registry, cfg, nil); err != nil {
		t.Fatalf("startup failed because one configured provider is absent, which is exactly what must not happen: %v", err)
	}

	views := registry.List(ctx)
	byID := make(map[string]provider.View, len(views))
	for _, view := range views {
		byID[view.ID] = view
	}

	for id := range defaultPriorities {
		if _, found := byID[id]; !found {
			t.Errorf("built-in provider %q disappeared because an unrelated external provider was unreachable", id)
		}
	}

	ghost, found := byID["ghost"]
	if !found {
		t.Fatalf("the configured provider is missing from the listing: an omitted entry reads as 'the config was ignored' and cannot be debugged from the API")
	}
	if ghost.Source != provider.SourceExternal {
		t.Errorf("source = %q, want %q", ghost.Source, provider.SourceExternal)
	}
	if len(ghost.Capabilities) != 0 {
		t.Errorf("capabilities = %v, want none: the manifest never arrived, so nothing about this provider is known", ghost.Capabilities)
	}
	if ghost.Health.Usable() {
		t.Errorf("a provider whose socket does not exist reports health %q, which counts as usable", ghost.Health.State)
	}
	if !strings.Contains(ghost.Health.Reason, missing) {
		t.Errorf("reason %q does not name the socket %q the operator configured", ghost.Health.Reason, missing)
	}
	if !strings.Contains(strings.ToLower(ghost.Health.Reason), "no such file") {
		t.Errorf("reason %q does not say what failed", ghost.Health.Reason)
	}
	// Nothing in the reason may read like an operator switch: looking for a disable switch that
	// nobody flipped is time wasted.
	if strings.Contains(strings.ToLower(ghost.Health.Reason), "disabled by") {
		t.Errorf("reason %q implies an operator turned the provider off", ghost.Health.Reason)
	}

	if searchers := registry.ByCapability(provider.CapSearch); len(searchers) == 0 {
		t.Error("no provider offers search after an external provider failed to load")
	}
}

// TestRegisterExternalRejectsManifestDeclaringAnUnimplementedCapability covers task T011: a
// manifest that promises work no v1 method can serve is refused at load, with an error that names
// the socket and the capability, rather than producing a provider that fails at its first call.
func TestRegisterExternalRejectsManifestDeclaringAnUnimplementedCapability(t *testing.T) {
	// "chat" is a real capability with no method in protocol v1, so a manifest declaring it is
	// precisely "declares a capability the manifest cannot carry out".
	socket := serveRawDescribe(t, `{"id":"half","name":"Half Finished","version":"1.0.0","kind":"metadata","capabilities":["details","chat"],"protocol":"`+plugin.ProtocolVersion+`"}`)

	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{{ID: "half", Socket: socket}}}
	registry := provider.NewRegistry(nil)
	ctx := context.Background()

	if err := providerruntime.RegisterExternal(ctx, registry, cfg); err != nil {
		t.Fatalf("an invalid manifest failed the whole load instead of isolating one provider: %v", err)
	}

	views := registry.List(ctx)
	if len(views) != 1 {
		t.Fatalf("registered providers = %d, want 1 unusable entry", len(views))
	}
	reason := views[0].Health.Reason
	for _, want := range []string{socket, "chat", "invalid manifest"} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason %q does not mention %q", reason, want)
		}
	}
	if views[0].Health.Usable() {
		t.Errorf("a rejected manifest still reports usable health %q", views[0].Health.State)
	}
	if len(views[0].Capabilities) != 0 {
		t.Errorf("capabilities = %v, want none for a provider that was rejected", views[0].Capabilities)
	}
}

// TestRegisterExternalRejectsForeignProtocolVersion is the versioning half of task T011: a peer
// speaking a protocol this service does not know must be refused with a message naming the
// socket, not guessed at.
func TestRegisterExternalRejectsForeignProtocolVersion(t *testing.T) {
	socket := serveRawDescribe(t, `{"id":"future","name":"From The Future","version":"2.0.0","kind":"metadata","capabilities":["search"],"protocol":"llm-catalog.provider.v2"}`)

	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{{ID: "future", Socket: socket}}}
	registry := provider.NewRegistry(nil)
	ctx := context.Background()

	if err := providerruntime.RegisterExternal(ctx, registry, cfg); err != nil {
		t.Fatalf("a foreign protocol failed the whole load: %v", err)
	}
	views := registry.List(ctx)
	if len(views) != 1 {
		t.Fatalf("registered providers = %d, want 1 unusable entry", len(views))
	}
	reason := views[0].Health.Reason
	for _, want := range []string{socket, "protocol", "llm-catalog.provider.v2"} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason %q does not mention %q", reason, want)
		}
	}
}

// TestRegisterExternalRequiresManifestIDToMatchConfiguration pins the identity rule: the
// configured id is the registry key, the API id and the key for persisted overrides, so a
// manifest that calls itself something else would give one provider two names.
func TestRegisterExternalRequiresManifestIDToMatchConfiguration(t *testing.T) {
	socket := servePlugin(t, testPluginImpl{manifest: manifestFor("other-name", "search")})

	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{{ID: "configured-name", Socket: socket}}}
	registry := provider.NewRegistry(nil)
	ctx := context.Background()

	if err := providerruntime.RegisterExternal(ctx, registry, cfg); err != nil {
		t.Fatalf("RegisterExternal: %v", err)
	}
	views := registry.List(ctx)
	if len(views) != 1 {
		t.Fatalf("registered providers = %d, want 1", len(views))
	}
	if views[0].ID != "configured-name" {
		t.Errorf("registered id = %q, want the configured id", views[0].ID)
	}
	reason := views[0].Health.Reason
	for _, want := range []string{"other-name", "configured-name", socket} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason %q does not mention %q", reason, want)
		}
	}
}

// TestRegisterExternalBoundsDescribeThatNeverAnswers covers task T014: a forked provider that
// accepts the connection and then says nothing must not hold startup open. The whole load is
// asserted to finish well inside a bound the default budget could not explain.
func TestRegisterExternalBoundsDescribeThatNeverAnswers(t *testing.T) {
	socket := serveSilentPeer(t)

	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{{ID: "mute", Socket: socket}}}
	registry := provider.NewRegistry(nil)
	ctx := context.Background()

	started := time.Now()
	err := providerruntime.RegisterExternal(ctx, registry, cfg, providerruntime.WithExternalTimeout(200*time.Millisecond))
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("a silent peer failed the whole load instead of isolating one provider: %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("loading a silent provider took %v; the describe is not bounded", elapsed)
	}

	views := registry.List(ctx)
	if len(views) != 1 {
		t.Fatalf("registered providers = %d, want 1 unusable entry", len(views))
	}
	reason := strings.ToLower(views[0].Health.Reason)
	if !strings.Contains(reason, "deadline exceeded") {
		t.Errorf("reason %q does not report that the describe ran out of time", views[0].Health.Reason)
	}
	if !strings.Contains(views[0].Health.Reason, socket) {
		t.Errorf("reason %q does not name the socket", views[0].Health.Reason)
	}
}

// TestRegisterExternalDuplicateAgainstBuiltinFailsLoudly covers task T015 and spec FR-009: two
// providers claiming one id must fail registration and name both, rather than one silently
// shadowing the other.
func TestRegisterExternalDuplicateAgainstBuiltinFailsLoudly(t *testing.T) {
	socket := servePlugin(t, testPluginImpl{manifest: manifestFor(providers.ProviderTMDB, "search")})

	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	cfg.ExternalProviders = []config.ExternalProvider{{ID: providers.ProviderTMDB, Socket: socket}}

	registry := provider.NewRegistry(nil)
	err := providerruntime.RegisterDefaults(context.Background(), registry, cfg, nil)
	if err == nil {
		t.Fatal("an external provider claiming a built-in id was registered without complaint")
	}
	if !errors.Is(err, provider.ErrDuplicateProvider) {
		t.Fatalf("error %v does not wrap %v", err, provider.ErrDuplicateProvider)
	}
	// Both sides must be identifiable from the message alone: which registration it collided
	// with, and which configuration entry produced it.
	for _, want := range []string{providers.ProviderTMDB, "registered:", "incoming:", "external_providers[0]"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestRegisterExternalHonoursPersistedDisableOverride covers task T012's second half: the
// configured flag is the starting state, and a provider switched off through the API stays off
// across a restart because Registry.Load applies the store's override afterwards.
func TestRegisterExternalHonoursPersistedDisableOverride(t *testing.T) {
	socket := servePlugin(t, testPluginImpl{manifest: manifestFor("community", "search")})

	store := &fakeSettingsStore{settings: map[string]provider.Setting{"community": {Enabled: boolPtr(false)}}}
	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{{ID: "community", Socket: socket}}}
	registry := provider.NewRegistry(store)
	ctx := context.Background()

	if err := providerruntime.RegisterExternal(ctx, registry, cfg); err != nil {
		t.Fatalf("RegisterExternal: %v", err)
	}
	if view, _ := registry.Get(ctx, "community"); !view.Enabled {
		t.Fatal("the configured default should have registered the provider enabled, before any persisted override is applied")
	}

	if err := registry.Load(ctx); err != nil {
		t.Fatalf("registry.Load: %v", err)
	}
	view, found := registry.Get(ctx, "community")
	if !found {
		t.Fatal("provider disappeared after loading persisted settings")
	}
	if view.Enabled {
		t.Fatal("the persisted disable override was not applied to the external provider")
	}
	if len(registry.ByCapability(provider.CapSearch)) != 0 {
		t.Error("a provider disabled by the operator is still being selected for search")
	}
}

// TestRegisterExternalHonoursConfiguredDisabledFlag covers pre-provisioning: a provider may be
// declared switched off, in which case it is registered with its manifest capabilities so that
// enabling it later through the API needs no restart.
func TestRegisterExternalHonoursConfiguredDisabledFlag(t *testing.T) {
	socket := servePlugin(t, testPluginImpl{manifest: manifestFor("community", "search")})

	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{
		{ID: "community", Socket: socket, Enabled: boolPtr(false)},
	}}
	registry := provider.NewRegistry(nil)
	ctx := context.Background()

	if err := providerruntime.RegisterExternal(ctx, registry, cfg); err != nil {
		t.Fatalf("RegisterExternal: %v", err)
	}
	view, found := registry.Get(ctx, "community")
	if !found {
		t.Fatal("a provider configured disabled vanished from the listing")
	}
	if view.Enabled {
		t.Error("enabled: false was ignored")
	}
	if len(view.Capabilities) != 1 || view.Capabilities[0] != provider.CapSearch {
		t.Errorf("capabilities = %v, want the manifest's [search] so enabling it later works without a restart", view.Capabilities)
	}
	if len(registry.ByCapability(provider.CapSearch)) != 0 {
		t.Error("a disabled provider is being selected for search")
	}
}

// TestRegisterExternalWithoutConfigurationChangesNothing is the runtime half of backward
// compatibility: no section, no work, no error, and — because registration is the only thing this
// call does — no registry mutation.
func TestRegisterExternalWithoutConfigurationChangesNothing(t *testing.T) {
	registry := provider.NewRegistry(nil)
	ctx := context.Background()

	if err := providerruntime.RegisterExternal(ctx, registry, nil); err != nil {
		t.Fatalf("RegisterExternal(nil config): %v", err)
	}
	if err := providerruntime.RegisterExternal(ctx, registry, &config.Config{}); err != nil {
		t.Fatalf("RegisterExternal(no external providers): %v", err)
	}
	if registry.Len() != 0 {
		t.Fatalf("registered providers = %d, want 0", registry.Len())
	}
}

// TestRegisterExternalRequiresRegistry is the guard against a wiring mistake that would otherwise
// panic inside the loader: there is nowhere to register, so the caller is told.
func TestRegisterExternalRequiresRegistry(t *testing.T) {
	cfg := &config.Config{ExternalProviders: []config.ExternalProvider{{ID: "community", Socket: "/run/x.sock"}}}
	if err := providerruntime.RegisterExternal(context.Background(), nil, cfg); err == nil {
		t.Fatal("RegisterExternal with a nil registry returned no error")
	}
}

// capabilityStrings renders capabilities for failure messages.
func capabilityStrings(capabilities []provider.Capability) []string {
	out := make([]string, len(capabilities))
	for i, c := range capabilities {
		out[i] = string(c)
	}
	return out
}
