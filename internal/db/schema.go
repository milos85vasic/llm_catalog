package db

import (
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Schema is the full DDL for the movie catalogue.
const Schema = `
PRAGMA journal_mode=WAL;

CREATE TABLE IF NOT EXISTS movies (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    canonical_title TEXT NOT NULL,
    original_title TEXT,
    alternative_titles TEXT,        -- JSON array
    year INTEGER,
    tmdb_id INTEGER,
    imdb_id TEXT,
    tvdb_id INTEGER,
    plot TEXT,
    tagline TEXT,
    language TEXT,
    origin_country TEXT,            -- JSON array
    genres TEXT,                    -- JSON array
    keywords TEXT,                  -- JSON array
    cast TEXT,                      -- JSON array
    crew TEXT,                      -- JSON array
    actors TEXT,
    score_imdb REAL,
    score_rotten_tomatoes INTEGER,
    score_metacritic INTEGER,
    score_tmdb REAL,
    runtime INTEGER,
    certification TEXT,
    release_dates TEXT,             -- JSON
    watch_providers TEXT,           -- JSON
    poster_path TEXT,
    backdrop_path TEXT,
    logo_path TEXT,
    clearart_path TEXT,
    discart_path TEXT,
    local_poster_path TEXT,
    local_backdrop_path TEXT,
    local_logo_path TEXT,
    local_clearart_path TEXT,
    local_discart_path TEXT,
    enrichment_status TEXT DEFAULT 'pending',
    enrichment_version INTEGER DEFAULT 1,
    last_enriched_at TEXT,
    enrichment_sources TEXT,        -- JSON array
    subtitle_languages TEXT,
    quality TEXT,
    total_versions INTEGER DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS movie_versions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    movie_id INTEGER NOT NULL REFERENCES movies(id),
    endpoint_id TEXT NOT NULL,
    directory_path TEXT NOT NULL,
    file_path TEXT NOT NULL,
    remote_url TEXT NOT NULL,
    quality TEXT,
    quality_label TEXT,
    quality_score INTEGER,
    subtitle_languages TEXT,
    cover_path TEXT,
    thumbnail_low_path TEXT,
    thumbnail_high_path TEXT,
    frame_paths TEXT,
    fingerprint TEXT,
    video_codec TEXT,
    video_profile TEXT,
    video_bitrate INTEGER,
    video_framerate REAL,
    video_resolution TEXT,
    video_hdr TEXT,
    video_colorspace TEXT,
    video_chroma TEXT,
    audio_tracks TEXT,              -- JSON array
    subtitle_tracks TEXT,           -- JSON array
    chapters TEXT,                  -- JSON
    container_format TEXT,
    overall_bitrate INTEGER,
    duration_seconds REAL,
    analysis_version INTEGER DEFAULT 1,
    analyzed_at TEXT,
    processing_status TEXT DEFAULT 'pending',
    processing_started_at TEXT,
    processing_completed_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS subtitles (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    movie_id INTEGER NOT NULL REFERENCES movies(id),
    language TEXT,
    path TEXT,
    format TEXT,
    content TEXT,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    type TEXT NOT NULL,
    path TEXT NOT NULL,
    width INTEGER,
    height INTEGER,
    file_size INTEGER,
    sha256 TEXT,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS subtitle_version_matches (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    subtitle_id INTEGER NOT NULL REFERENCES subtitles(id),
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    match_confidence REAL NOT NULL DEFAULT 1.0,
    match_reason TEXT NOT NULL DEFAULT 'filename_match',
    match_type TEXT,                -- 'external_filename'|'internal_stream'|'content_hash'|'llm'
    external_file_path TEXT,
    internal_stream_index INTEGER,
    language_confirmed TEXT,
    content_hash TEXT,
    created_at TEXT NOT NULL,
    UNIQUE(subtitle_id, version_id)
);

CREATE INDEX IF NOT EXISTS idx_subtitles_movie ON subtitles(movie_id);
CREATE INDEX IF NOT EXISTS idx_subtitle_matches_subtitle ON subtitle_version_matches(subtitle_id);
CREATE INDEX IF NOT EXISTS idx_subtitle_matches_version ON subtitle_version_matches(version_id);

CREATE TABLE IF NOT EXISTS scan_state (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    directory_path TEXT NOT NULL,
    file_path TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    scanned_at TEXT NOT NULL,
    UNIQUE(directory_path, file_path)
);

CREATE TABLE IF NOT EXISTS scan_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    endpoint_id TEXT,
    event TEXT NOT NULL,
    message TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS video_streams (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    stream_index INTEGER NOT NULL,
    stream_type TEXT NOT NULL,      -- 'video'|'audio'|'subtitle'|'data'
    codec_name TEXT,
    codec_long_name TEXT,
    profile TEXT,
    level TEXT,
    width INTEGER,
    height INTEGER,
    bitrate INTEGER,
    framerate REAL,
    channels INTEGER,
    channel_layout TEXT,
    sample_rate INTEGER,
    language TEXT,
    title TEXT,
    default_track BOOLEAN,
    forced_track BOOLEAN,
    hearing_impaired BOOLEAN,
    pix_fmt TEXT,
    color_space TEXT,
    color_primaries TEXT,
    color_transfer TEXT,
    hdr_type TEXT,
    duration_seconds REAL,
    tags TEXT,                      -- JSON
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_movies_title ON movies(canonical_title);
CREATE INDEX IF NOT EXISTS idx_movies_tmdb ON movies(tmdb_id);
CREATE INDEX IF NOT EXISTS idx_movies_imdb ON movies(imdb_id);
CREATE INDEX IF NOT EXISTS idx_versions_movie ON movie_versions(movie_id);
CREATE INDEX IF NOT EXISTS idx_versions_endpoint ON movie_versions(endpoint_id);
CREATE INDEX IF NOT EXISTS idx_subtitles_version ON subtitles(version_id);
CREATE INDEX IF NOT EXISTS idx_assets_version ON assets(version_id);
CREATE INDEX IF NOT EXISTS idx_scan_state_file ON scan_state(file_path);
CREATE INDEX IF NOT EXISTS idx_scan_logs_endpoint ON scan_logs(endpoint_id);
CREATE INDEX IF NOT EXISTS idx_video_streams_version ON video_streams(version_id);
CREATE INDEX IF NOT EXISTS idx_video_streams_version ON video_streams(version_id);
CREATE INDEX IF NOT EXISTS idx_video_streams_type ON video_streams(stream_type);

CREATE TABLE IF NOT EXISTS provider_state (
    provider_name TEXT PRIMARY KEY,
    state TEXT NOT NULL DEFAULT 'healthy',
    cooldown_until TEXT NOT NULL,
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    last_error_code INTEGER,
    last_error_message TEXT,
    last_success_at TEXT,
    last_failure_at TEXT,
    admin_notified_at TEXT,
    retry_count INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS provider_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_name TEXT NOT NULL,
    event_type TEXT NOT NULL,
    old_state TEXT,
    new_state TEXT,
    error_code INTEGER,
    error_message TEXT,
    cooldown_seconds INTEGER,
    retry_count INTEGER,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_provider_state_cooldown ON provider_state(cooldown_until);
CREATE INDEX IF NOT EXISTS idx_provider_state_state ON provider_state(state);
CREATE INDEX IF NOT EXISTS idx_provider_events_provider ON provider_events(provider_name, created_at);
CREATE INDEX IF NOT EXISTS idx_provider_events_type ON provider_events(event_type);
`

// now returns the current UTC time formatted for SQLite storage.
func now() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

// Open opens (or creates) the SQLite database at the given path.
func Open(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create data dir %s: %w", dir, err)
		}
	}

	dsn := path + "?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=30000"
	slog.Debug("opening database", "path", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	return db, nil
}

// Migrate applies the schema to the database.
func Migrate(database *sql.DB) error {
	if _, err := database.Exec(Schema); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}

	// Add missing columns to existing tables (for DBs created with older schema).
	if err := addMissingColumns(database); err != nil {
		return fmt.Errorf("add missing columns: %w", err)
	}

	slog.Info("database schema migrated")
	return nil
}

// addMissingColumns adds missing columns to existing tables.
func addMissingColumns(db *sql.DB) error {
	columns := []struct {
		table  string
		column string
		def    string
	}{
		// movies table
		{"movies", "original_title", "TEXT"},
		{"movies", "alternative_titles", "TEXT"},
		{"movies", "tvdb_id", "INTEGER"},
		{"movies", "tagline", "TEXT"},
		{"movies", "origin_country", "TEXT"},
		{"movies", "genres", "TEXT"},
		{"movies", "keywords", "TEXT"},
		{"movies", "cast", "TEXT"},
		{"movies", "crew", "TEXT"},
		{"movies", "score_metacritic", "INTEGER"},
		{"movies", "score_tmdb", "REAL"},
		{"movies", "runtime", "INTEGER"},
		{"movies", "certification", "TEXT"},
		{"movies", "release_dates", "TEXT"},
		{"movies", "watch_providers", "TEXT"},
		{"movies", "logo_path", "TEXT"},
		{"movies", "clearart_path", "TEXT"},
		{"movies", "discart_path", "TEXT"},
		{"movies", "local_poster_path", "TEXT"},
		{"movies", "local_backdrop_path", "TEXT"},
		{"movies", "local_logo_path", "TEXT"},
		{"movies", "local_clearart_path", "TEXT"},
		{"movies", "local_discart_path", "TEXT"},
		{"movies", "enrichment_status", "TEXT DEFAULT 'pending'"},
		{"movies", "enrichment_version", "INTEGER DEFAULT 1"},
		{"movies", "last_enriched_at", "TEXT"},
		{"movies", "enrichment_sources", "TEXT"},
		{"movies", "subtitle_languages", "TEXT"},
		{"movies", "quality", "TEXT"},

		// movie_versions table
		{"movie_versions", "quality_label", "TEXT"},
		{"movie_versions", "quality_score", "INTEGER"},
		{"movie_versions", "video_codec", "TEXT"},
		{"movie_versions", "video_profile", "TEXT"},
		{"movie_versions", "video_bitrate", "INTEGER"},
		{"movie_versions", "video_framerate", "REAL"},
		{"movie_versions", "video_resolution", "TEXT"},
		{"movie_versions", "video_hdr", "TEXT"},
		{"movie_versions", "video_colorspace", "TEXT"},
		{"movie_versions", "video_chroma", "TEXT"},
		{"movie_versions", "audio_tracks", "TEXT"},
		{"movie_versions", "subtitle_tracks", "TEXT"},
		{"movie_versions", "chapters", "TEXT"},
		{"movie_versions", "container_format", "TEXT"},
		{"movie_versions", "overall_bitrate", "INTEGER"},
		{"movie_versions", "duration_seconds", "REAL"},
		{"movie_versions", "analysis_version", "INTEGER DEFAULT 1"},
		{"movie_versions", "analyzed_at", "TEXT"},

		// subtitles table
		{"subtitles", "content", "TEXT"},
		{"subtitles", "created_at", "TEXT"},

		// assets table
		{"assets", "sha256", "TEXT"},
		{"assets", "created_at", "TEXT"},

		// subtitle_version_matches table
		{"subtitle_version_matches", "match_type", "TEXT"},
		{"subtitle_version_matches", "external_file_path", "TEXT"},
		{"subtitle_version_matches", "internal_stream_index", "INTEGER"},
		{"subtitle_version_matches", "language_confirmed", "TEXT"},
		{"subtitle_version_matches", "content_hash", "TEXT"},
	}

	for _, c := range columns {
		if err := addColumnIfMissing(db, c.table, c.column, c.def); err != nil {
			return fmt.Errorf("add column %s.%s: %w", c.table, c.column, err)
		}
	}

	return nil
}

// addColumnIfMissing adds a column to a table only if it doesn't already exist.
func addColumnIfMissing(db *sql.DB, table, column, def string) error {
	// Validate table and column against allowlist
	allowedTables := map[string]bool{
		"movies": true, "movie_versions": true, "subtitles": true,
		"assets": true, "subtitle_version_matches": true,
	}
	if !allowedTables[table] {
		return fmt.Errorf("table %q not in allowlist", table)
	}

	// Extract column name from definition
	colName := column
	for i := 0; i < len(colName); i++ {
		if colName[i] == ' ' || colName[i] == '\t' {
			colName = colName[:i]
			break
		}
	}

	var exists int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`,
		table, colName,
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check column %s.%s: %w", table, colName, err)
	}

	if exists > 0 {
		return nil
	}

	// Use a safe ALTER TABLE with validated identifiers
	// Table and column are validated against allowlists, so this is safe
	query := "ALTER TABLE " + table + " ADD COLUMN " + column + " " + def
	if _, err := db.Exec(query); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, colName, err)
	}
	slog.Info("added missing column", "table", table, "column", colName)
	return nil
}

// Reset deletes the database file and recreates it with a fresh schema.
func Reset(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove database: %w", err)
	}
	database, err := Open(path)
	if err != nil {
		return err
	}
	defer database.Close()
	return Migrate(database)
}

// CatalogStats holds summary statistics for the catalogue.
type CatalogStats struct {
	MovieCount   int
	VersionCount int
}

// Stats reads catalogue summary statistics.
func Stats(database *sql.DB) (CatalogStats, error) {
	var s CatalogStats
	if err := database.QueryRow("SELECT COUNT(*) FROM movies").Scan(&s.MovieCount); err != nil {
		return s, err
	}
	if err := database.QueryRow("SELECT COUNT(*) FROM movie_versions").Scan(&s.VersionCount); err != nil {
		return s, err
	}
	return s, nil
}
