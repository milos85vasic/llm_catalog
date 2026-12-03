package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultStorageBaseDir is the default root for every at-scale storage location
// (SQLite catalogue, downloaded cover art, generated thumbnails, extracted video
// frames, logs, scan state). It deliberately lives on the large data volume so
// the utility never fills the root filesystem.
//
// Operators relocate everything at once with storage.base_dir (or, for the
// legacy per-component keys, database.path / assets.root).
const DefaultStorageBaseDir = "/mnt/DATA7TB/llm_catalog"

// Legacy (pre-storage-section) defaults. They are recognised and treated as
// "not set" so an untouched config.yaml transparently picks up the
// storage-derived paths. Any other value is honoured as an explicit override.
const (
	legacyDatabasePath   = "./data/movie_catalog.sqlite"
	legacyAssetsRoot     = "./assets"
	legacyLoggingOutput  = "./logs/catalog.log"
	legacyScanStateFile  = "./data/scan_state.json"
	databaseFileName     = "movie_catalog.sqlite"
	logFileName          = "catalog.log"
	defaultDataSubdir    = "data"
	defaultAssetsSubdir  = "assets"
	defaultTempSubdir    = "tmp"
	defaultLogsSubdir    = "logs"
	defaultStateSubdir   = "state"
	defaultStateFileName = "scan_state.json"
)

// Endpoint represents a single scan target (one of potentially many).
type Endpoint struct {
	ID                    string `yaml:"id"`
	Name                  string `yaml:"name"`
	Type                  string `yaml:"type"`
	Root                  string `yaml:"root"`
	Username              string `yaml:"username"`
	Password              string `yaml:"password"`
	Domain                string `yaml:"domain"`
	Workgroup             string `yaml:"workgroup"`
	Port                  int    `yaml:"port"`
	TimeoutSeconds        int    `yaml:"timeout_seconds"`
	MaxConcurrentListings int    `yaml:"max_concurrent_listings"`
	// Enabled controls whether this endpoint is scanned.
	// Disabled endpoints are never removed — they are simply skipped.
	// Existing data from previously-scanned disabled endpoints remains in the DB.
	Enabled bool `yaml:"enabled"`
	// RetryCount is the number of retry attempts for SMB connection failures.
	// Defaults to 3 if not set.
	RetryCount int `yaml:"retry_count"`
	// RetryDelaySeconds is the delay between retry attempts in seconds.
	// Defaults to 5 if not set.
	RetryDelaySeconds int `yaml:"retry_delay_seconds"`
}

// Database config.
type Database struct {
	Path               string `yaml:"path"`
	WalMode            bool   `yaml:"wal_mode"`
	MaxOpenConnections int    `yaml:"max_open_connections"`
	MaxIdleConnections int    `yaml:"max_idle_connections"`
}

// Storage configures where every growing, at-scale artefact is written.
//
// Everything else in this file that names a path (database.path, assets.root,
// logging.output, rescan.state_file) is kept for backwards compatibility and
// takes precedence over the corresponding Storage field when set explicitly.
// Any field left empty resolves under BaseDir, so moving one knob moves the
// entire footprint.
type Storage struct {
	// BaseDir is the root directory for all storage. Default: /mnt/DATA7TB/llm_catalog
	BaseDir string `yaml:"base_dir"`
	// DatabasePath is the SQLite catalogue file. Default: <base_dir>/data/movie_catalog.sqlite
	DatabasePath string `yaml:"database_path"`
	// AssetsRoot is the root for cover art, thumbnails, and extracted frames.
	// Default: <base_dir>/assets
	AssetsRoot string `yaml:"assets_root"`
	// TempDir is scratch space for large transient files (ffmpeg/analyse
	// work dirs, partial downloads). Default: <base_dir>/tmp
	// Long-running scans should export TMPDIR to this value.
	TempDir string `yaml:"temp_dir"`
	// LogsDir holds rotated log files. Default: <base_dir>/logs
	LogsDir string `yaml:"logs_dir"`
	// StateFile holds the incremental rescan state. Default: <base_dir>/state/scan_state.json
	StateFile string `yaml:"state_file"`
}

// Assets config.
type Assets struct {
	Root                    string `yaml:"root"`
	CoversDir               string `yaml:"covers_dir"`
	ThumbnailsDir           string `yaml:"thumbnails_dir"`
	FramesDir               string `yaml:"frames_dir"`
	CoverSize               string `yaml:"cover_size"`
	ThumbnailLowHeight      int    `yaml:"thumbnail_low_height"`
	ThumbnailHighHeight     int    `yaml:"thumbnail_high_height"`
	ThumbnailQuality        int    `yaml:"thumbnail_quality"`
	ThumbnailFormat         string `yaml:"thumbnail_format"`
	GenerateVideoThumbnails bool   `yaml:"generate_video_thumbnails"`
	FrameSampleIntervalSec  int    `yaml:"frame_sample_interval_seconds"`
}

// Scanner config.
type Scanner struct {
	WorkerCount                 int      `yaml:"worker_count"`
	RootDivisionDepth           int      `yaml:"root_division_depth"`
	SkipUnchanged               bool     `yaml:"skip_unchanged"`
	HashAlgorithm               string   `yaml:"hash_algorithm"`
	FastScan                    bool     `yaml:"fast_scan"`
	VideoExtensions             []string `yaml:"video_extensions"`
	SubtitleExtensions          []string `yaml:"subtitle_extensions"`
	MetadataConfidenceThreshold float64  `yaml:"metadata_confidence_threshold"`
}

// TMDB config.
type TMDB struct {
	APIKey             string `yaml:"api_key"`
	APIReadAccessToken string `yaml:"api_read_access_token"`
	BaseURL            string `yaml:"base_url"`
	ImageBaseURL       string `yaml:"image_base_url"`
	TimeoutSeconds     int    `yaml:"timeout_seconds"`
	RateLimitPerSecond int    `yaml:"rate_limit_per_second"`
	EnableOMDBFallback bool   `yaml:"enable_omdb_fallback"`
}

// OMDB config.
type OMDB struct {
	APIKeys            []string `yaml:"api_keys"`
	APIKey             string   `yaml:"api_key"` // deprecated, use api_keys
	BaseURL            string   `yaml:"base_url"`
	TimeoutSeconds     int      `yaml:"timeout_seconds"`
	RateLimitPerSecond int      `yaml:"rate_limit_per_second"`
}

// LLM config references the provider chain file.
type LLM struct {
	ConfigPath      string `yaml:"config_path"`
	Sequential      bool   `yaml:"sequential"`
	MaxConcurrent   int    `yaml:"max_concurrent"`
	TimeoutSeconds  int    `yaml:"timeout_seconds"`
	MaxRetries      int    `yaml:"max_retries"`
	OnlyOnAmbiguous bool   `yaml:"only_on_ambiguous"`
}

// FanartTV config.
type FanartTV struct {
	APIKey             string `yaml:"api_key"`
	BaseURL            string `yaml:"base_url"`
	TimeoutSeconds     int    `yaml:"timeout_seconds"`
	RateLimitPerSecond int    `yaml:"rate_limit_per_second"`
}

// Watchmode config.
type Watchmode struct {
	APIKey             string `yaml:"api_key"`
	BaseURL            string `yaml:"base_url"`
	TimeoutSeconds     int    `yaml:"timeout_seconds"`
	RateLimitPerSecond int    `yaml:"rate_limit_per_second"`
}

// Trakt config.
type Trakt struct {
	ClientID           string `yaml:"client_id"`
	ClientSecret       string `yaml:"client_secret"`
	BaseURL            string `yaml:"base_url"`
	TimeoutSeconds     int    `yaml:"timeout_seconds"`
	RateLimitPerSecond int    `yaml:"rate_limit_per_second"`
}

// Simkl config.
type Simkl struct {
	ClientID           string `yaml:"client_id"`
	ClientSecret       string `yaml:"client_secret"`
	BaseURL            string `yaml:"base_url"`
	TimeoutSeconds     int    `yaml:"timeout_seconds"`
	RateLimitPerSecond int    `yaml:"rate_limit_per_second"`
}

// OpenCV config.
type OpenCV struct {
	Enabled                bool    `yaml:"enabled"`
	LibraryPath            string  `yaml:"library_path"`
	ExtractFrames          bool    `yaml:"extract_frames"`
	FramesPerVideo         int     `yaml:"frames_per_video"`
	DeterministicThreshold float64 `yaml:"deterministic_threshold"`
}

// Rescan config.
type Rescan struct {
	FullRescanHours int    `yaml:"full_rescan_hours"`
	DetectChanges   bool   `yaml:"detect_changes"`
	StateFile       string `yaml:"state_file"`
}

// Logging config.
type Logging struct {
	Level            string `yaml:"level"`
	Format           string `yaml:"format"`
	Output           string `yaml:"output"`
	RotateMaxSizeMB  int    `yaml:"rotate_max_size_mb"`
	RotateMaxBackups int    `yaml:"rotate_max_backups"`
}

// DefaultExternalPriority is the priority an external provider runs at when the operator did
// not set one.
//
// The built-in adapters occupy 10..60 (TMDB 10 through Fanart 60) with the LLM fallback at
// 100, so 70 places a community provider after every built-in and before the LLM fallback: an
// unset external provider adds a fallback, it never silently pre-empts a provider the
// operator already trusts. Anyone who wants theirs first sets a lower priority explicitly.
const DefaultExternalPriority = 70

// ExternalProvider configures one out-of-process provider that the service loads at startup.
//
// It is the configuration half of the plugin protocol: pkg/plugin can speak to a forked
// provider, and this is how an operator tells the running service that one exists. Only a
// Unix socket is supported — the protocol carries no transport security, so it must stay on
// the host it serves rather than cross a boundary it cannot defend.
type ExternalProvider struct {
	// ID is the key this service registers the provider under: it is what /api/v1/providers
	// lists, what `catalog providers` addresses, and what the persisted enable/priority
	// overrides are stored against. It must equal the id the provider declares in its own
	// manifest, so one provider is never known by two names.
	ID string `yaml:"id"`
	// Socket is the Unix socket path the provider listens on. It is required: there is no
	// default, because guessing a socket path would connect the service to whichever process
	// happened to own it.
	Socket string `yaml:"socket"`
	// Priority orders this provider among the others sharing a capability; lower runs first.
	// Zero means "not set" and resolves to DefaultExternalPriority — use a positive value, 1 for
	// the front of the queue. The rule is applied by validation and again at load time, so a
	// provider can never end up at priority 0 by way of a Config that skipped validation.
	Priority int `yaml:"priority"`
	// Enabled is the startup state. Absent means enabled: naming a provider in this list is
	// the statement that it should be used. The flag is a pointer so an absent key stays
	// distinguishable from an explicit false — a provider can be pre-provisioned switched off.
	// An operator's later PATCH through the API is persisted and applied over this value.
	Enabled *bool `yaml:"enabled"`
}

// EnabledOrDefault reports the configured enabled flag, defaulting to enabled.
func (e ExternalProvider) EnabledOrDefault() bool {
	if e.Enabled == nil {
		return true
	}
	return *e.Enabled
}

// Config is the root configuration structure.
type Config struct {
	Endpoints []Endpoint `yaml:"endpoints"`
	// ExternalProviders lists out-of-process providers to load at startup. The section is
	// optional: absent means no external providers, which is exactly the behaviour every
	// deployment had before this section existed.
	ExternalProviders []ExternalProvider `yaml:"external_providers"`
	// Storage is the single knob for all at-scale, operator-configurable paths.
	Storage   Storage   `yaml:"storage"`
	Database  Database  `yaml:"database"`
	Assets    Assets    `yaml:"assets"`
	Scanner   Scanner   `yaml:"scanner"`
	TMDB      TMDB      `yaml:"tmdb"`
	OMDB      OMDB      `yaml:"omdb"`
	FanartTV  FanartTV  `yaml:"fanart_tv"`
	Watchmode Watchmode `yaml:"watchmode"`
	Trakt     Trakt     `yaml:"trakt"`
	Simkl     Simkl     `yaml:"simkl"`
	LLM       LLM       `yaml:"llm"`
	OpenCV    OpenCV    `yaml:"opencv"`
	Rescan    Rescan    `yaml:"rescan"`
	Logging   Logging   `yaml:"logging"`

	// Warnings holds non-fatal storage-path findings raised by validate()
	// (for example a path under /tmp or the system root). They are logged and
	// exposed here so callers and tests can inspect the resolved state.
	Warnings []string `yaml:"-"`
}

// Load reads a YAML config file and populates the Config struct.
// Missing files return an error; missing fields get zero values.
// DefaultConfigPath is used when no override is given.
const DefaultConfigPath = "config.yaml"

// LoadDefault loads the configuration, honouring the CATALOG_CONFIG environment variable.
//
// The path is overridable because a second configuration is a normal need, not a special
// case: running the service against a local stand-in for a third-party API must not mean
// editing the production config and remembering to edit it back.
func LoadDefault() (*Config, error) {
	path := strings.TrimSpace(os.Getenv("CATALOG_CONFIG"))
	if path == "" {
		path = DefaultConfigPath
	}
	return Load(path)
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	if err := cfg.validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (c *Config) validate() error {
	if len(c.Endpoints) == 0 {
		return fmt.Errorf("config must define at least one endpoint")
	}

	// Resolve every storage path before anything else so downstream layers
	// (db, assets, logging) always receive absolute, fully-defaulted paths.
	c.Warnings = c.resolveStorage()
	for _, w := range c.Warnings {
		slog.Warn("unsafe storage path", "detail", w)
	}

	if c.Scanner.WorkerCount <= 0 {
		c.Scanner.WorkerCount = 8
	}
	if c.Scanner.HashAlgorithm == "" {
		c.Scanner.HashAlgorithm = "sha256"
	}
	if c.TMDB.RateLimitPerSecond <= 0 {
		c.TMDB.RateLimitPerSecond = 4
	}
	if c.Assets.CoverSize == "" {
		c.Assets.CoverSize = "original"
	}
	// Asset subdirectories must be distinct and non-empty, otherwise every
	// artefact family would collide inside assets.root.
	if c.Assets.CoversDir == "" {
		c.Assets.CoversDir = "covers"
	}
	if c.Assets.ThumbnailsDir == "" {
		c.Assets.ThumbnailsDir = "thumbnails"
	}
	if c.Assets.FramesDir == "" {
		c.Assets.FramesDir = "frames"
	}
	// Default retry settings for endpoints
	for i := range c.Endpoints {
		if c.Endpoints[i].RetryCount <= 0 {
			c.Endpoints[i].RetryCount = 3
		}
		if c.Endpoints[i].RetryDelaySeconds <= 0 {
			c.Endpoints[i].RetryDelaySeconds = 5
		}
	}
	if err := c.validateExternalProviders(); err != nil {
		return err
	}
	return nil
}

// validateExternalProviders rejects an external provider list the service could not load, and
// applies the documented defaults.
//
// Validation is shape-only: it never dials a socket and never stats one, because a provider
// being down is a runtime condition the service reports (an unusable registry entry), not a
// reason to refuse to start. What it does refuse is a list that cannot be acted on at all —
// an entry with no id, an entry with no socket, or two entries claiming one id. The last is a
// configuration error no ordering can resolve honestly, and catching it here names the two
// entries instead of leaving the registry to reject the second one with only an id to go on.
func (c *Config) validateExternalProviders() error {
	seen := make(map[string]int, len(c.ExternalProviders))
	for i := range c.ExternalProviders {
		entry := &c.ExternalProviders[i]
		entry.ID = strings.TrimSpace(entry.ID)
		if entry.ID == "" {
			return fmt.Errorf("external_providers[%d]: id is required; it is the name this provider is listed and addressed by", i)
		}
		if previous, duplicate := seen[entry.ID]; duplicate {
			return fmt.Errorf("external_providers[%d]: id %q is already used by external_providers[%d]; give each provider a distinct id", i, entry.ID, previous)
		}
		seen[entry.ID] = i

		if strings.TrimSpace(entry.Socket) == "" {
			return fmt.Errorf("external_providers[%d] (%s): socket is required; it is the Unix socket path the provider listens on", i, entry.ID)
		}
		// Resolved like every other path in this package so a socket written as ~/run/x.sock
		// works from any working directory. No warning is raised for /tmp the way storage
		// paths raise one: a socket there is a legitimate choice and holds no catalogue data.
		entry.Socket = resolvePath(entry.Socket)

		if entry.Priority == 0 {
			entry.Priority = DefaultExternalPriority
		}
	}
	return nil
}

// resolveStorage applies the storage defaults and precedence rules and returns
// any non-fatal path warnings. It creates nothing on disk: directory and file
// creation belongs to the db and assets layers.
//
// Precedence, most specific first, for each location:
//
//	database.path  > storage.database_path > <storage.base_dir>/data/movie_catalog.sqlite
//	assets.root    > storage.assets_root   > <storage.base_dir>/assets
//	logging.output > <storage.logs_dir>/catalog.log
//	rescan.state_file > storage.state_file > <storage.base_dir>/state/scan_state.json
//	storage.temp_dir > <storage.base_dir>/tmp
//	storage.base_dir > DefaultStorageBaseDir
//
// A legacy default value (./data/movie_catalog.sqlite, ./assets,
// ./logs/catalog.log, ./data/scan_state.json) is treated as "not set" so that
// an unmodified config transparently follows the storage section. Relative
// paths are resolved against the current working directory and then made
// absolute, so runtime behaviour never depends on later chdir calls.
func (c *Config) resolveStorage() []string {
	var warnings []string

	base := c.Storage.BaseDir
	if isUnset(base) {
		base = DefaultStorageBaseDir
	}
	base = resolvePath(base)
	c.Storage.BaseDir = base
	warnings = append(warnings, pathWarnings("storage.base_dir", base)...)

	// --- database ---------------------------------------------------------
	switch {
	case !isUnsetOrLegacy(c.Database.Path, legacyDatabasePath):
		// explicit per-component override wins; keep as-is below
	case !isUnset(c.Storage.DatabasePath):
		c.Database.Path = c.Storage.DatabasePath
	default:
		c.Database.Path = filepath.Join(base, defaultDataSubdir, databaseFileName)
	}
	c.Database.Path = resolvePath(c.Database.Path)
	warnings = append(warnings, pathWarnings("database.path", c.Database.Path)...)

	// --- assets -----------------------------------------------------------
	switch {
	case !isUnsetOrLegacy(c.Assets.Root, legacyAssetsRoot):
		// explicit per-component override wins
	case !isUnset(c.Storage.AssetsRoot):
		c.Assets.Root = c.Storage.AssetsRoot
	default:
		c.Assets.Root = filepath.Join(base, defaultAssetsSubdir)
	}
	c.Assets.Root = resolvePath(c.Assets.Root)
	warnings = append(warnings, pathWarnings("assets.root", c.Assets.Root)...)

	// --- logs -------------------------------------------------------------
	var logsDir string
	if !isUnsetOrLegacy(c.Logging.Output, legacyLoggingOutput) {
		// Explicit log file path wins. Only resolve its directory so we never
		// rewrite an operator's chosen file name.
		logsDir = resolvePath(filepath.Dir(c.Logging.Output))
		c.Logging.Output = filepath.Join(logsDir, filepath.Base(c.Logging.Output))
	} else {
		logsDir = c.Storage.LogsDir
		if isUnset(logsDir) {
			logsDir = filepath.Join(base, defaultLogsSubdir)
		}
		logsDir = resolvePath(logsDir)
		c.Logging.Output = filepath.Join(logsDir, logFileName)
	}
	c.Storage.LogsDir = logsDir
	warnings = append(warnings, pathWarnings("logging.output", c.Logging.Output)...)

	// --- rescan state -----------------------------------------------------
	switch {
	case !isUnsetOrLegacy(c.Rescan.StateFile, legacyScanStateFile):
		// explicit override wins
	case !isUnset(c.Storage.StateFile):
		c.Rescan.StateFile = c.Storage.StateFile
	default:
		c.Rescan.StateFile = filepath.Join(base, defaultStateSubdir, defaultStateFileName)
	}
	c.Rescan.StateFile = resolvePath(c.Rescan.StateFile)
	c.Storage.StateFile = c.Rescan.StateFile
	warnings = append(warnings, pathWarnings("rescan.state_file", c.Rescan.StateFile)...)

	// --- scratch space ----------------------------------------------------
	tmpDir := c.Storage.TempDir
	if isUnset(tmpDir) {
		tmpDir = filepath.Join(base, defaultTempSubdir)
	}
	tmpDir = resolvePath(tmpDir)
	c.Storage.TempDir = tmpDir
	warnings = append(warnings, pathWarnings("storage.temp_dir", c.Storage.TempDir)...)

	// Mirror the resolved values back into the storage section so the effective
	// configuration is fully inspectable from the Storage struct alone.
	c.Storage.DatabasePath = c.Database.Path
	c.Storage.AssetsRoot = c.Assets.Root

	return warnings
}

// isUnset reports whether a configured path string carries no value.
func isUnset(p string) bool { return strings.TrimSpace(p) == "" }

// isUnsetOrLegacy reports whether p is empty or still holds the old default
// (compared after Clean so "./data/x" and "data/x" match).
func isUnsetOrLegacy(p, legacy string) bool {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return true
	}
	return filepath.Clean(trimmed) == filepath.Clean(legacy)
}

// resolvePath expands a leading ~ and returns an absolute, cleaned path.
// Empty input stays empty so callers can distinguish "unset".
func resolvePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		// Abs only fails when the working directory is gone; the cleaned input
		// is still the best available answer.
		return filepath.Clean(p)
	}
	return abs
}

// systemDirs are locations where a growing data file must never be written.
var systemDirs = []string{
	"/usr", "/etc", "/bin", "/sbin", "/lib", "/lib64", "/sys", "/proc",
	"/boot", "/dev", "/run", "/srv", "/opt",
}

// pathWarnings describes why a resolved path is dangerous to write to, or
// returns nil when it is acceptable. It never mutates state and never stats a
// path, so it is safe to call during validation.
func pathWarnings(label, path string) []string {
	if path == "" {
		return nil
	}
	clean := filepath.Clean(path)
	if clean == "/" {
		return []string{label + " resolves to the filesystem root; refusing to treat the system root as storage"}
	}
	if clean == "/tmp" || strings.HasPrefix(clean, "/tmp/") {
		return []string{label + " resolves under /tmp, which is world-writable and wiped on reboot"}
	}
	for _, dir := range systemDirs {
		if clean == dir || strings.HasPrefix(clean, dir+"/") {
			return []string{label + " resolves under the system directory " + dir + "; this is almost certainly a mistake"}
		}
	}
	return nil
}
