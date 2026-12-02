package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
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

// Config is the root configuration structure.
type Config struct {
	Endpoints []Endpoint `yaml:"endpoints"`
	Database  Database   `yaml:"database"`
	Assets    Assets     `yaml:"assets"`
	Scanner   Scanner    `yaml:"scanner"`
	TMDB      TMDB       `yaml:"tmdb"`
	OMDB      OMDB       `yaml:"omdb"`
	FanartTV  FanartTV   `yaml:"fanart_tv"`
	Watchmode Watchmode  `yaml:"watchmode"`
	Trakt     Trakt      `yaml:"trakt"`
	Simkl     Simkl      `yaml:"simkl"`
	LLM       LLM        `yaml:"llm"`
	OpenCV    OpenCV     `yaml:"opencv"`
	Rescan    Rescan     `yaml:"rescan"`
	Logging   Logging    `yaml:"logging"`
}

// Load reads a YAML config file and populates the Config struct.
// Missing files return an error; missing fields get zero values.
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
	if c.Database.Path == "" {
		return fmt.Errorf("config.database.path is required")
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
	// Default retry settings for endpoints
	for i := range c.Endpoints {
		if c.Endpoints[i].RetryCount <= 0 {
			c.Endpoints[i].RetryCount = 3
		}
		if c.Endpoints[i].RetryDelaySeconds <= 0 {
			c.Endpoints[i].RetryDelaySeconds = 5
		}
	}
	return nil
}
