package db

import (
	"database/sql"
	"fmt"
	"log/slog"
)

// MovieRow represents a canonical movie.
type MovieRow struct {
	ID                  int64
	CanonicalTitle      string
	Year                int
	TMDBID              int
	IMDBID              string
	Plot                string
	Language            string
	Actors              string
	ScoreIMDB           float64
	ScoreRottenTomatoes float64
	TotalVersions       int
	CreatedAt           string
	UpdatedAt           string
}

// VersionRow represents one instance of a movie in a directory.
type VersionRow struct {
	ID                int64
	MovieID           int64
	EndpointID        string
	DirectoryPath     string
	FilePath          string
	RemoteURL         string
	Quality           string
	SubtitleLanguages string
	CoverPath         string
	ThumbnailLowPath  string
	ThumbnailHighPath string
	FramePaths        string
	Fingerprint       string
	CreatedAt         string
	UpdatedAt         string
}

// SubtitleRow represents a subtitle file matched to one or more versions.
type SubtitleRow struct {
	ID              int64
	VersionID       int64
	MovieID         int64
	Language        string
	Path            string
	Format          string
	CreatedAt       string
	MatchConfidence float64
	MatchReason     string
}

// UpsertMovieTx inserts or updates a canonical movie within an existing transaction.
func UpsertMovieTx(tx *sql.Tx, m MovieRow) (int64, error) {
	ts := now()

	var existingID int64
	err := tx.QueryRow(
		`SELECT id FROM movies WHERE canonical_title = ? AND COALESCE(year, 0) = COALESCE(?, 0) LIMIT 1`,
		m.CanonicalTitle, m.Year,
	).Scan(&existingID)

	if err == sql.ErrNoRows {
		res, err := tx.Exec(
			`INSERT INTO movies (canonical_title, year, tmdb_id, imdb_id, plot, language, actors, score_imdb, score_rotten_tomatoes, total_versions, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.CanonicalTitle, m.Year, m.TMDBID, m.IMDBID, m.Plot, m.Language, m.Actors,
			m.ScoreIMDB, m.ScoreRottenTomatoes, 1, ts, ts,
		)
		if err != nil {
			return 0, fmt.Errorf("insert movie: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return 0, fmt.Errorf("last insert id: %w", err)
		}
		slog.Debug("inserted movie", "title", m.CanonicalTitle, "id", id)
		return id, nil
	}
	if err != nil {
		return 0, fmt.Errorf("query existing movie: %w", err)
	}

	if _, err := tx.Exec(
		`UPDATE movies SET year=COALESCE(?, year), tmdb_id=COALESCE(?, tmdb_id), imdb_id=COALESCE(?, imdb_id),
			plot=COALESCE(?, plot), language=COALESCE(?, language), actors=COALESCE(?, actors),
			score_imdb=COALESCE(?, score_imdb), score_rotten_tomatoes=COALESCE(?, score_rotten_tomatoes),
			total_versions = total_versions + 1, updated_at=?
		 WHERE id = ?`,
		m.Year, m.TMDBID, m.IMDBID, m.Plot, m.Language, m.Actors,
		m.ScoreIMDB, m.ScoreRottenTomatoes, ts, existingID,
	); err != nil {
		return 0, fmt.Errorf("update movie: %w", err)
	}
	slog.Debug("updated movie", "title", m.CanonicalTitle, "id", existingID)
	return existingID, nil
}

// InsertVersionTx inserts a movie version row within an existing transaction.
func InsertVersionTx(tx *sql.Tx, v VersionRow) (int64, error) {
	ts := now()
	res, err := tx.Exec(
		`INSERT INTO movie_versions (movie_id, endpoint_id, directory_path, file_path, remote_url, quality,
			subtitle_languages, cover_path, thumbnail_low_path, thumbnail_high_path, frame_paths, fingerprint, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.MovieID, v.EndpointID, v.DirectoryPath, v.FilePath, v.RemoteURL, v.Quality,
		v.SubtitleLanguages, v.CoverPath, v.ThumbnailLowPath, v.ThumbnailHighPath, v.FramePaths,
		v.Fingerprint, ts, ts,
	)
	if err != nil {
		return 0, fmt.Errorf("insert version: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return id, nil
}

// InsertSubtitleTx inserts a subtitle row within an existing transaction and returns the new subtitle ID.
func InsertSubtitleTx(tx *sql.Tx, versionID, movieID int64, language, path, format string) (int64, error) {
	ts := now()
	res, err := tx.Exec(
		`INSERT INTO subtitles (version_id, movie_id, language, path, format, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		versionID, movieID, language, path, format, ts,
	)
	if err != nil {
		return 0, fmt.Errorf("insert subtitle: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return id, nil
}

// InsertSubtitleVersionMatchTx records a many-to-many match between a subtitle and a version.
func InsertSubtitleVersionMatchTx(tx *sql.Tx, subtitleID, versionID int64, confidence float64, reason string) error {
	ts := now()
	_, err := tx.Exec(
		`INSERT INTO subtitle_version_matches (subtitle_id, version_id, match_confidence, match_reason, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		subtitleID, versionID, confidence, reason, ts,
	)
	if err != nil {
		return fmt.Errorf("insert subtitle version match: %w", err)
	}
	return nil
}

// GetSubtitlesByVersion returns all subtitles matched to a specific version.
func GetSubtitlesByVersion(database *sql.DB, versionID int64) ([]SubtitleRow, error) {
	rows, err := database.Query(`
		SELECT s.id, s.version_id, s.movie_id, s.language, s.path, s.format, s.created_at,
		       svm.match_confidence, svm.match_reason
		FROM subtitles s
		LEFT JOIN subtitle_version_matches svm ON svm.subtitle_id = s.id AND svm.version_id = ?
		WHERE s.version_id = ?
	`, versionID, versionID)
	if err != nil {
		return nil, fmt.Errorf("query subtitles by version: %w", err)
	}
	defer rows.Close()

	var result []SubtitleRow
	for rows.Next() {
		var s SubtitleRow
		if err := rows.Scan(&s.ID, &s.VersionID, &s.MovieID, &s.Language, &s.Path, &s.Format, &s.CreatedAt,
			&s.MatchConfidence, &s.MatchReason); err != nil {
			return nil, fmt.Errorf("scan subtitle row: %w", err)
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

// GetSubtitlesByMovie returns all subtitles associated with any version of a movie.
func GetSubtitlesByMovie(database *sql.DB, movieID int64) ([]SubtitleRow, error) {
	rows, err := database.Query(`
		SELECT DISTINCT s.id, s.version_id, s.movie_id, s.language, s.path, s.format, s.created_at,
		       svm.match_confidence, svm.match_reason
		FROM subtitles s
		JOIN movie_versions mv ON mv.id = s.version_id
		LEFT JOIN subtitle_version_matches svm ON svm.subtitle_id = s.id
		WHERE mv.movie_id = ?
		ORDER BY s.language, s.path
	`, movieID)
	if err != nil {
		return nil, fmt.Errorf("query subtitles by movie: %w", err)
	}
	defer rows.Close()

	var result []SubtitleRow
	for rows.Next() {
		var s SubtitleRow
		if err := rows.Scan(&s.ID, &s.VersionID, &s.MovieID, &s.Language, &s.Path, &s.Format, &s.CreatedAt,
			&s.MatchConfidence, &s.MatchReason); err != nil {
			return nil, fmt.Errorf("scan subtitle row: %w", err)
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

// InsertSubtitle inserts a subtitle row for a version.
func InsertSubtitle(database *sql.DB, versionID, movieID int64, language, path, format string) error {
	_, err := database.Exec(
		`INSERT INTO subtitles (version_id, movie_id, language, path, format) VALUES (?, ?, ?, ?, ?)`,
		versionID, movieID, language, path, format,
	)
	if err != nil {
		return fmt.Errorf("insert subtitle: %w", err)
	}
	return nil
}

// InsertAssetTx inserts an asset row within an existing transaction.
func InsertAssetTx(tx *sql.Tx, versionID int64, typ, filePath string, width, height, fileSize int) error {
	_, err := tx.Exec(
		`INSERT INTO assets (version_id, type, path, width, height, file_size) VALUES (?, ?, ?, ?, ?, ?)`,
		versionID, typ, filePath, width, height, fileSize,
	)
	if err != nil {
		return fmt.Errorf("insert asset: %w", err)
	}
	return nil
}

// UpsertScanStateTx records a file fingerprint within an existing transaction.
func UpsertScanStateTx(tx *sql.Tx, directoryPath, filePath, fingerprint string) error {
	ts := now()
	_, err := tx.Exec(
		`INSERT INTO scan_state (directory_path, file_path, fingerprint, scanned_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(directory_path, file_path) DO UPDATE SET fingerprint=excluded.fingerprint, scanned_at=excluded.scanned_at`,
		directoryPath, filePath, fingerprint, ts,
	)
	if err != nil {
		return fmt.Errorf("upsert scan state: %w", err)
	}
	return nil
}

// InsertVersion inserts a movie version row.
func InsertVersion(database *sql.DB, v VersionRow) (int64, error) {
	ts := now()
	res, err := database.Exec(
		`INSERT INTO movie_versions (movie_id, endpoint_id, directory_path, file_path, remote_url, quality,
			subtitle_languages, cover_path, thumbnail_low_path, thumbnail_high_path, frame_paths, fingerprint, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.MovieID, v.EndpointID, v.DirectoryPath, v.FilePath, v.RemoteURL, v.Quality,
		v.SubtitleLanguages, v.CoverPath, v.ThumbnailLowPath, v.ThumbnailHighPath, v.FramePaths,
		v.Fingerprint, ts, ts,
	)
	if err != nil {
		return 0, fmt.Errorf("insert version: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return id, nil
}

// InsertAsset inserts an asset row for a version.
func InsertAsset(database *sql.DB, versionID int64, typ, filePath string, width, height, fileSize int) error {
	_, err := database.Exec(
		`INSERT INTO assets (version_id, type, path, width, height, file_size) VALUES (?, ?, ?, ?, ?, ?)`,
		versionID, typ, filePath, width, height, fileSize,
	)
	if err != nil {
		return fmt.Errorf("insert asset: %w", err)
	}
	return nil
}

// UpsertScanState records a file fingerprint in scan_state.
func UpsertScanState(database *sql.DB, directoryPath, filePath, fingerprint string) error {
	ts := now()
	_, err := database.Exec(
		`INSERT INTO scan_state (directory_path, file_path, fingerprint, scanned_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(directory_path, file_path) DO UPDATE SET fingerprint=excluded.fingerprint, scanned_at=excluded.scanned_at`,
		directoryPath, filePath, fingerprint, ts,
	)
	if err != nil {
		return fmt.Errorf("upsert scan state: %w", err)
	}
	return nil
}

// GetScanState returns the stored fingerprint for a file, or empty string if not found.
func GetScanState(database *sql.DB, filePath string) (string, error) {
	var fingerprint string
	err := database.QueryRow(
		`SELECT fingerprint FROM scan_state WHERE file_path = ? ORDER BY id DESC LIMIT 1`,
		filePath,
	).Scan(&fingerprint)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query scan state: %w", err)
	}
	return fingerprint, nil
}

// LogScanEvent writes a scan log entry.
func LogScanEvent(database *sql.DB, endpointID, event, message string) error {
	now := now()
	_, err := database.Exec(
		`INSERT INTO scan_logs (endpoint_id, event, message, created_at) VALUES (?, ?, ?, ?)`,
		endpointID, event, message, now,
	)
	if err != nil {
		return fmt.Errorf("log scan event: %w", err)
	}
	return nil
}

// CountByFingerprint checks if a fingerprint already exists (dedup across versions).
func CountByFingerprint(database *sql.DB, fingerprint string) (int, error) {
	var count int
	err := database.QueryRow(
		`SELECT COUNT(*) FROM movie_versions WHERE fingerprint = ?`,
		fingerprint,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count fingerprint: %w", err)
	}
	return count, nil
}
