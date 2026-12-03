package config

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testConfig returns a minimal config that satisfies endpoint validation but
// leaves every storage path unset, so tests exercise the defaulting logic.
func testConfig() *Config {
	return &Config{
		Endpoints: []Endpoint{
			{ID: "test", Name: "Test", Root: "smb://test/share", Enabled: true},
		},
	}
}

// silenceLogs keeps validate()'s deliberate danger warnings out of test output.
func silenceLogs(t *testing.T) *slog.Logger {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return prev
}

func TestConfig_Load(t *testing.T) {
	// Test loading a valid config
	cfg, err := Load("../../config.yaml.example")
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	if len(cfg.Endpoints) != 2 {
		t.Errorf("expected 2 endpoints, got %d", len(cfg.Endpoints))
	}

	if cfg.Endpoints[0].ID != "synology-home" {
		t.Errorf("expected endpoint id 'synology-home', got %q", cfg.Endpoints[0].ID)
	}
	if cfg.Endpoints[0].Root != "smb://synology4.local/data18/Филмови" {
		t.Errorf("expected root 'smb://synology4.local/data18/Филмови', got %q", cfg.Endpoints[0].Root)
	}

	// Every storage path in the example template must resolve under the
	// documented default base directory.
	wantDB := filepath.Join(DefaultStorageBaseDir, "data", "movie_catalog.sqlite")
	if cfg.Database.Path != wantDB {
		t.Errorf("expected database path %q, got %q", wantDB, cfg.Database.Path)
	}
	if !filepath.IsAbs(cfg.Database.Path) {
		t.Errorf("expected absolute database path, got %q", cfg.Database.Path)
	}

	if cfg.Scanner.WorkerCount != 8 {
		t.Errorf("expected worker_count 8, got %d", cfg.Scanner.WorkerCount)
	}

	if cfg.Scanner.FastScan != true {
		t.Errorf("expected fast_scan true, got %v", cfg.Scanner.FastScan)
	}

	if cfg.Assets.CoverSize != "original" {
		t.Errorf("expected cover_size 'original', got %q", cfg.Assets.CoverSize)
	}

	if cfg.TMDB.APIKey == "" {
		t.Error("expected TMDB API key to be set")
	}

	if cfg.TMDB.APIReadAccessToken == "" {
		t.Error("expected TMDB API read access token to be set")
	}
}

func TestConfig_Load_MissingFile(t *testing.T) {
	_, err := Load("nonexistent.yaml")
	if err == nil {
		t.Fatal("expected error for non-existent config file")
	}
}

func TestConfig_Validate_EmptyEndpoints(t *testing.T) {
	cfg := &Config{}
	err := cfg.validate()
	if err == nil {
		t.Fatal("expected error for empty endpoints")
	}
}

// Storage omitted entirely: every location must resolve under
// /mnt/DATA7TB/llm_catalog, and validation must not fail on a missing
// database.path any more (it is derived, not required).
func TestStorage_DefaultsUnderDataVolume(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}

	base := DefaultStorageBaseDir
	if base != "/mnt/DATA7TB/llm_catalog" {
		t.Fatalf("unexpected DefaultStorageBaseDir %q", base)
	}

	checks := []struct {
		name string
		got  string
		want string
	}{
		{"storage.base_dir", cfg.Storage.BaseDir, base},
		{"database.path", cfg.Database.Path, filepath.Join(base, "data", "movie_catalog.sqlite")},
		{"assets.root", cfg.Assets.Root, filepath.Join(base, "assets")},
		{"storage.database_path", cfg.Storage.DatabasePath, filepath.Join(base, "data", "movie_catalog.sqlite")},
		{"storage.assets_root", cfg.Storage.AssetsRoot, filepath.Join(base, "assets")},
		{"storage.temp_dir", cfg.Storage.TempDir, filepath.Join(base, "tmp")},
		{"storage.logs_dir", cfg.Storage.LogsDir, filepath.Join(base, "logs")},
		{"storage.state_file", cfg.Storage.StateFile, filepath.Join(base, "state", "scan_state.json")},
		{"logging.output", cfg.Logging.Output, filepath.Join(base, "logs", "catalog.log")},
		{"rescan.state_file", cfg.Rescan.StateFile, filepath.Join(base, "state", "scan_state.json")},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
		if !filepath.IsAbs(c.got) {
			t.Errorf("%s = %q, want an absolute path", c.name, c.got)
		}
	}

	if len(cfg.Warnings) != 0 {
		t.Errorf("expected no warnings for default paths, got %v", cfg.Warnings)
	}

	// The default asset subdirectories must be distinct, never empty.
	if cfg.Assets.CoversDir == "" || cfg.Assets.ThumbnailsDir == "" || cfg.Assets.FramesDir == "" {
		t.Errorf("expected defaulted asset subdirectories, got %+v", cfg.Assets)
	}
}

// A config that still carries the pre-storage legacy values must be treated as
// "unset" so an untouched config.yaml transparently follows the storage base.
func TestStorage_LegacyDefaultsAreIgnored(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	cfg.Database.Path = "./data/movie_catalog.sqlite"
	cfg.Assets.Root = "./assets"
	cfg.Logging.Output = "./logs/catalog.log"
	cfg.Rescan.StateFile = "./data/scan_state.json"

	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}

	if want := filepath.Join(DefaultStorageBaseDir, "data", "movie_catalog.sqlite"); cfg.Database.Path != want {
		t.Errorf("legacy database.path not ignored: got %q, want %q", cfg.Database.Path, want)
	}
	if want := filepath.Join(DefaultStorageBaseDir, "assets"); cfg.Assets.Root != want {
		t.Errorf("legacy assets.root not ignored: got %q, want %q", cfg.Assets.Root, want)
	}
	if want := filepath.Join(DefaultStorageBaseDir, "logs", "catalog.log"); cfg.Logging.Output != want {
		t.Errorf("legacy logging.output not ignored: got %q, want %q", cfg.Logging.Output, want)
	}
	if want := filepath.Join(DefaultStorageBaseDir, "state", "scan_state.json"); cfg.Rescan.StateFile != want {
		t.Errorf("legacy rescan.state_file not ignored: got %q, want %q", cfg.Rescan.StateFile, want)
	}
}

// Explicit per-component keys beat the storage-section values, which in turn
// beat the base_dir-derived defaults.
func TestStorage_ExplicitComponentPathsWin(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	cfg.Storage.BaseDir = filepath.Join(t.TempDir(), "catalog")
	cfg.Storage.DatabasePath = filepath.Join(t.TempDir(), "ignored", "db.sqlite")
	cfg.Storage.AssetsRoot = filepath.Join(t.TempDir(), "ignored", "assets")
	cfg.Database.Path = filepath.Join(t.TempDir(), "explicit", "custom.sqlite")
	cfg.Assets.Root = filepath.Join(t.TempDir(), "explicit", "custom-assets")

	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}

	if !strings.HasSuffix(cfg.Database.Path, filepath.Join("explicit", "custom.sqlite")) {
		t.Errorf("explicit database.path did not win: got %q", cfg.Database.Path)
	}
	if !strings.HasSuffix(cfg.Assets.Root, filepath.Join("explicit", "custom-assets")) {
		t.Errorf("explicit assets.root did not win: got %q", cfg.Assets.Root)
	}
	// The resolved values are mirrored back so the effective config is
	// inspectable from the Storage struct alone.
	if cfg.Storage.DatabasePath != cfg.Database.Path {
		t.Errorf("storage.database_path = %q, want mirror of database.path %q", cfg.Storage.DatabasePath, cfg.Database.Path)
	}
	if cfg.Storage.AssetsRoot != cfg.Assets.Root {
		t.Errorf("storage.assets_root = %q, want mirror of assets.root %q", cfg.Storage.AssetsRoot, cfg.Assets.Root)
	}
}

// storage.database_path must beat the base_dir-derived default while the
// top-level database.path stays empty.
func TestStorage_DatabasePathBeatsBaseDir(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	base := filepath.Join(t.TempDir(), "catalog")
	cfg.Storage.BaseDir = base
	cfg.Storage.DatabasePath = filepath.Join(t.TempDir(), "elsewhere", "cat.sqlite")

	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}
	if !strings.HasSuffix(cfg.Database.Path, filepath.Join("elsewhere", "cat.sqlite")) {
		t.Errorf("storage.database_path did not win: got %q", cfg.Database.Path)
	}
	// Assets still follow base_dir.
	if want := filepath.Join(base, "assets"); cfg.Assets.Root != want {
		t.Errorf("assets.root = %q, want %q", cfg.Assets.Root, want)
	}
}

// A custom storage.base_dir moves every derived location at once.
func TestStorage_CustomBaseDirMovesEverything(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	base := filepath.Join(t.TempDir(), "big-volume", "llm_catalog")
	cfg.Storage.BaseDir = base

	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}

	if cfg.Storage.BaseDir != base {
		t.Errorf("storage.base_dir = %q, want %q", cfg.Storage.BaseDir, base)
	}
	wants := map[string]string{
		"database.path":       filepath.Join(base, "data", "movie_catalog.sqlite"),
		"assets.root":         filepath.Join(base, "assets"),
		"storage.temp_dir":    filepath.Join(base, "tmp"),
		"storage.logs_dir":    filepath.Join(base, "logs"),
		"logging.output":      filepath.Join(base, "logs", "catalog.log"),
		"rescan.state_file":   filepath.Join(base, "state", "scan_state.json"),
		"storage.state_file":  filepath.Join(base, "state", "scan_state.json"),
		"storage.assets_root": filepath.Join(base, "assets"),
	}
	got := map[string]string{
		"database.path":       cfg.Database.Path,
		"assets.root":         cfg.Assets.Root,
		"storage.temp_dir":    cfg.Storage.TempDir,
		"storage.logs_dir":    cfg.Storage.LogsDir,
		"logging.output":      cfg.Logging.Output,
		"rescan.state_file":   cfg.Rescan.StateFile,
		"storage.state_file":  cfg.Storage.StateFile,
		"storage.assets_root": cfg.Storage.AssetsRoot,
	}
	for key, want := range wants {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}

	// The assets subdirectories must be joinable under the new root.
	for _, sub := range []string{cfg.Assets.CoversDir, cfg.Assets.ThumbnailsDir, cfg.Assets.FramesDir} {
		if full := filepath.Join(cfg.Assets.Root, sub); !strings.HasPrefix(full, base+string(filepath.Separator)) {
			t.Errorf("asset subdirectory %q escapes %q", full, base)
		}
	}
}

// Relative paths are resolved against the current working directory and then
// made absolute, so a later chdir cannot silently relocate storage.
func TestStorage_RelativePathsResolveAgainstWorkingDirectory(t *testing.T) {
	silenceLogs(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	cwd = filepath.Clean(cwd)

	t.Run("relative base_dir", func(t *testing.T) {
		cfg := testConfig()
		cfg.Storage.BaseDir = "relative-base"
		if err := cfg.validate(); err != nil {
			t.Fatalf("validate returned error: %v", err)
		}
		wantBase := filepath.Join(cwd, "relative-base")
		if cfg.Storage.BaseDir != wantBase {
			t.Errorf("storage.base_dir = %q, want %q", cfg.Storage.BaseDir, wantBase)
		}
		if want := filepath.Join(wantBase, "data", "movie_catalog.sqlite"); cfg.Database.Path != want {
			t.Errorf("database.path = %q, want %q", cfg.Database.Path, want)
		}
		if want := filepath.Join(wantBase, "assets"); cfg.Assets.Root != want {
			t.Errorf("assets.root = %q, want %q", cfg.Assets.Root, want)
		}
		if want := filepath.Join(wantBase, "tmp"); cfg.Storage.TempDir != want {
			t.Errorf("storage.temp_dir = %q, want %q", cfg.Storage.TempDir, want)
		}
	})

	t.Run("relative explicit component paths", func(t *testing.T) {
		cfg := testConfig()
		cfg.Database.Path = "relative/db.sqlite"
		cfg.Assets.Root = "rel-assets"
		cfg.Storage.TempDir = "rel-tmp"
		if err := cfg.validate(); err != nil {
			t.Fatalf("validate returned error: %v", err)
		}
		if want := filepath.Join(cwd, "relative", "db.sqlite"); cfg.Database.Path != want {
			t.Errorf("database.path = %q, want %q", cfg.Database.Path, want)
		}
		if want := filepath.Join(cwd, "rel-assets"); cfg.Assets.Root != want {
			t.Errorf("assets.root = %q, want %q", cfg.Assets.Root, want)
		}
		if want := filepath.Join(cwd, "rel-tmp"); cfg.Storage.TempDir != want {
			t.Errorf("storage.temp_dir = %q, want %q", cfg.Storage.TempDir, want)
		}
	})

	t.Run("dot slash prefix is cleaned", func(t *testing.T) {
		cfg := testConfig()
		cfg.Storage.BaseDir = "./dot-base/"
		if err := cfg.validate(); err != nil {
			t.Fatalf("validate returned error: %v", err)
		}
		if want := filepath.Join(cwd, "dot-base"); cfg.Storage.BaseDir != want {
			t.Errorf("storage.base_dir = %q, want %q", cfg.Storage.BaseDir, want)
		}
	})
}

// A leading ~ expands to the user's home directory.
func TestStorage_TildeExpansion(t *testing.T) {
	silenceLogs(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home directory available: %v", err)
	}
	cfg := testConfig()
	cfg.Storage.BaseDir = "~/catalog-tilde-test"
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}
	want := filepath.Join(home, "catalog-tilde-test")
	if cfg.Storage.BaseDir != want {
		t.Errorf("storage.base_dir = %q, want %q", cfg.Storage.BaseDir, want)
	}
	if wantDB := filepath.Join(want, "data", "movie_catalog.sqlite"); cfg.Database.Path != wantDB {
		t.Errorf("database.path = %q, want %q", cfg.Database.Path, wantDB)
	}
}

// storage.temp_dir is configurable independently and expands like the rest.
func TestStorage_TempDirOverride(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	scratch := filepath.Join(t.TempDir(), "scratch")
	cfg.Storage.TempDir = scratch
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}
	if cfg.Storage.TempDir != scratch {
		t.Errorf("storage.temp_dir = %q, want %q", cfg.Storage.TempDir, scratch)
	}
	// Base dir defaults independently of the temp dir.
	if cfg.Storage.BaseDir != DefaultStorageBaseDir {
		t.Errorf("storage.base_dir = %q, want %q", cfg.Storage.BaseDir, DefaultStorageBaseDir)
	}
}

// Dangerous locations must produce loud warnings, never silent acceptance — and
// never a hard failure, so an operator mid-migration is not locked out.
func TestStorage_DangerousPathsWarn(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	cfg.Database.Path = "/tmp/db.sqlite"
	cfg.Assets.Root = "/etc/llm-catalog/assets"
	cfg.Storage.TempDir = "/"

	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}
	if len(cfg.Warnings) < 3 {
		t.Fatalf("expected at least 3 warnings, got %d: %v", len(cfg.Warnings), cfg.Warnings)
	}

	joined := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{"/tmp", "/etc", "filesystem root"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected a warning mentioning %q, got:\n%s", want, joined)
		}
	}
}

func TestStorage_SafePathsDoNotWarn(t *testing.T) {
	silenceLogs(t)
	cfg := testConfig()
	base := filepath.Join(t.TempDir(), "catalog")
	cfg.Storage.BaseDir = base
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("expected no warnings for %q, got %v", base, cfg.Warnings)
	}
}

// validate() resolves paths but must never create them; creation belongs to the
// db and assets layers.
func TestStorage_ValidateCreatesNothing(t *testing.T) {
	silenceLogs(t)
	root := t.TempDir()
	cfg := testConfig()
	cfg.Storage.BaseDir = filepath.Join(root, "catalog")

	if err := cfg.validate(); err != nil {
		t.Fatalf("validate returned error: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("validate created %d entries under %q: %v", len(entries), root, entries)
	}
}

// An overridable config path is what lets the service be pointed at a local stand-in for a
// third-party API without editing the production configuration.
func TestLoadDefault_HonoursEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "local.yaml")
	if err := os.WriteFile(path, []byte("endpoints: []\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	t.Setenv("CATALOG_CONFIG", path)
	// endpoints is empty, so validation must reject it - proving the override path was read
	// rather than the default config.yaml, which is valid.
	if _, err := LoadDefault(); err == nil {
		t.Fatal("expected the override file to be read and rejected for having no endpoints")
	}
}

func TestLoadDefault_UsesDefaultWhenEnvEmpty(t *testing.T) {
	t.Setenv("CATALOG_CONFIG", "")
	cfg, err := LoadDefault()
	if err == nil {
		// The repository's config.yaml is loadable, so this is the expected branch.
		if cfg == nil {
			t.Fatal("nil config with no error")
		}
		return
	}
	// A missing default file is an acceptable outcome in a test sandbox; what must not
	// happen is reading some other path.
	if !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("error should name the default path, got: %v", err)
	}
}
