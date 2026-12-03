package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// externalConfigBase is the smallest configuration that satisfies validation, so each test
// below differs from it in exactly one way and the failure it causes is unambiguous.
const externalConfigBase = `endpoints:
  - id: test
    name: Test
    root: smb://test/share
    enabled: true
storage:
  base_dir: /mnt/DATA7TB/llm_catalog_config_test
`

// writeConfigFile writes body to a temporary config file and returns its path.
func writeConfigFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return path
}

// TestExternalProviders_AbsentSectionChangesNothing is the backward-compatibility test for this
// whole feature. The risk being pinned is not the new field but the old deployments: a config
// file written before external providers existed must load into exactly the same values, and an
// empty section must be indistinguishable from no section at all.
func TestExternalProviders_AbsentSectionChangesNothing(t *testing.T) {
	silenceLogs(t)

	without, err := Load(writeConfigFile(t, externalConfigBase))
	if err != nil {
		t.Fatalf("Load without the section: %v", err)
	}
	if without.ExternalProviders != nil {
		t.Fatalf("a config without external_providers produced %d entries, want none", len(without.ExternalProviders))
	}

	withEmpty, err := Load(writeConfigFile(t, externalConfigBase+"external_providers: []\n"))
	if err != nil {
		t.Fatalf("Load with an empty section: %v", err)
	}
	if len(withEmpty.ExternalProviders) != 0 {
		t.Fatalf("an empty section produced %d entries, want none", len(withEmpty.ExternalProviders))
	}

	without.ExternalProviders = []ExternalProvider{}
	if !reflect.DeepEqual(without, withEmpty) {
		t.Fatalf("an empty external_providers section changed the resolved configuration:\nwithout: %+v\nwith:    %+v", without, withEmpty)
	}
}

// TestExternalProviders_ValidList pins the schema an operator writes and the defaults applied to
// the fields they omit.
func TestExternalProviders_ValidList(t *testing.T) {
	silenceLogs(t)

	cfg, err := Load(writeConfigFile(t, externalConfigBase+`external_providers:
  - id: community
    socket: /run/llm-catalog/community.sock
    priority: 15
    enabled: false
  - id: minimal
    socket: /run/llm-catalog/minimal.sock
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.ExternalProviders) != 2 {
		t.Fatalf("external providers = %d, want 2", len(cfg.ExternalProviders))
	}

	full := cfg.ExternalProviders[0]
	if full.ID != "community" || full.Socket != "/run/llm-catalog/community.sock" || full.Priority != 15 {
		t.Errorf("first entry = %+v, want id community, socket /run/llm-catalog/community.sock, priority 15", full)
	}
	if full.Enabled == nil {
		t.Fatalf("an explicit enabled: false was dropped, so the operator cannot tell it apart from an absent flag")
	}
	if full.EnabledOrDefault() {
		t.Errorf("enabled: false was not honoured")
	}

	minimal := cfg.ExternalProviders[1]
	if minimal.Priority != DefaultExternalPriority {
		t.Errorf("default priority = %d, want %d", minimal.Priority, DefaultExternalPriority)
	}
	if minimal.Enabled != nil {
		t.Errorf("an omitted enabled flag was materialised as %v, want it left absent", *minimal.Enabled)
	}
	if !minimal.EnabledOrDefault() {
		t.Errorf("an omitted enabled flag must default to enabled: naming a provider in the list is the statement that it should be used")
	}
}

// TestExternalProviders_DefaultPriorityRunsAfterBuiltins pins the ordering claim behind the
// default: an unset external provider must not silently pre-empt a built-in.
func TestExternalProviders_DefaultPriorityRunsAfterBuiltins(t *testing.T) {
	if DefaultExternalPriority <= 60 {
		t.Errorf("DefaultExternalPriority = %d; built-in adapters occupy 10..60, so an unset external provider would jump the queue", DefaultExternalPriority)
	}
}

// TestExternalProviders_MissingID covers the first validation rule: an entry that cannot be
// named cannot be listed, enabled or disabled.
func TestExternalProviders_MissingID(t *testing.T) {
	silenceLogs(t)

	_, err := Load(writeConfigFile(t, externalConfigBase+`external_providers:
  - socket: /run/llm-catalog/community.sock
`))
	if err == nil {
		t.Fatal("a provider entry with no id was accepted")
	}
	for _, want := range []string{"external_providers[0]", "id is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestExternalProviders_MissingSocket covers the second rule: without a socket there is nothing
// to connect to, and inventing a default path would attach the service to whichever process
// happened to own it.
func TestExternalProviders_MissingSocket(t *testing.T) {
	silenceLogs(t)

	_, err := Load(writeConfigFile(t, externalConfigBase+`external_providers:
  - id: community
    socket: "   "
`))
	if err == nil {
		t.Fatal("a provider entry with a blank socket was accepted")
	}
	for _, want := range []string{"external_providers[0]", "community", "socket is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestExternalProviders_DuplicateIDs covers the third rule. The error names both entries,
// because "duplicate id" without the index leaves the operator searching a long list.
func TestExternalProviders_DuplicateIDs(t *testing.T) {
	silenceLogs(t)

	_, err := Load(writeConfigFile(t, externalConfigBase+`external_providers:
  - id: community
    socket: /run/llm-catalog/a.sock
  - id: community
    socket: /run/llm-catalog/b.sock
`))
	if err == nil {
		t.Fatal("two entries sharing one id were accepted")
	}
	for _, want := range []string{"external_providers[1]", "external_providers[0]", `"community"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}
