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
    year INTEGER,
    tmdb_id INTEGER,
    imdb_id TEXT,
    plot TEXT,
    language TEXT,
    actors TEXT,
    score_imdb REAL,
    score_rotten_tomatoes REAL,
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
    subtitle_languages TEXT,
    cover_path TEXT,
    thumbnail_low_path TEXT,
    thumbnail_high_path TEXT,
    frame_paths TEXT,
    fingerprint TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS subtitles (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    movie_id INTEGER NOT NULL REFERENCES movies(id),
    language TEXT,
    path TEXT,
    format TEXT
);

CREATE TABLE IF NOT EXISTS assets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    type TEXT NOT NULL,
    path TEXT NOT NULL,
    width INTEGER,
    height INTEGER,
    file_size INTEGER
);

CREATE TABLE IF NOT EXISTS subtitle_version_matches (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    subtitle_id INTEGER NOT NULL REFERENCES subtitles(id),
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    match_confidence REAL NOT NULL DEFAULT 1.0,
    match_reason TEXT NOT NULL DEFAULT 'filename_match',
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

CREATE INDEX IF NOT EXISTS idx_movies_title ON movies(canonical_title);
CREATE INDEX IF NOT EXISTS idx_versions_movie ON movie_versions(movie_id);
CREATE INDEX IF NOT EXISTS idx_versions_endpoint ON movie_versions(endpoint_id);
CREATE INDEX IF NOT EXISTS idx_subtitles_version ON subtitles(version_id);
CREATE INDEX IF NOT EXISTS idx_assets_version ON assets(version_id);
CREATE INDEX IF NOT EXISTS idx_scan_state_file ON scan_state(file_path);
CREATE INDEX IF NOT EXISTS idx_scan_logs_endpoint ON scan_logs(endpoint_id);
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

	dsn := path + "?_journal_mode=WAL&_foreign_keys=on"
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
	// This is the only column migration needed; both table and column are hardcoded.
	if err := addMovieIDToSubtitles(database); err != nil {
		return fmt.Errorf("migrate subtitles.movie_id: %w", err)
	}

	slog.Info("database schema migrated")
	return nil
}

// addMovieIDToSubtitles adds the movie_id column to subtitles if it doesn't exist.
func addMovieIDToSubtitles(db *sql.DB) error {
	var exists int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('subtitles') WHERE name = 'movie_id'`,
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check column: %w", err)
	}
	if exists > 0 {
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE subtitles ADD COLUMN movie_id INTEGER REFERENCES movies(id)`); err != nil {
		return fmt.Errorf("add column: %w", err)
	}
	slog.Info("added missing column", "table", "subtitles", "column", "movie_id")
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
