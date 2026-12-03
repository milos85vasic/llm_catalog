package db

import (
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// MovieRow represents a canonical movie.
type MovieRow struct {
	ID                  int64
	CanonicalTitle      string
	OriginalTitle       string
	AlternativeTitles   string
	Year                int
	TMDBID              int
	IMDBID              string
	TVDBID              int
	Plot                string
	Tagline             string
	Language            string
	OriginCountry       string
	Genres              string
	Keywords            string
	Cast                string
	Crew                string
	Actors              string
	ScoreIMDB           float64
	ScoreRottenTomatoes int
	ScoreMetacritic     int
	ScoreTMDb           float64
	Runtime             int
	Certification       string
	ReleaseDates        string
	WatchProviders      string
	PosterPath          string
	BackdropPath        string
	LogoPath            string
	ClearartPath        string
	DiscartPath         string
	LocalPosterPath     string
	LocalBackdropPath   string
	LocalLogoPath       string
	LocalClearartPath   string
	LocalDiscartPath    string
	EnrichmentStatus    string
	EnrichmentVersion   int
	LastEnrichedAt      string
	EnrichmentSources   string
	SubtitleLanguages   string
	Quality             string
	TotalVersions       int
	CreatedAt           string
	UpdatedAt           string
}

// VersionRow represents one instance of a movie in a directory.
type VersionRow struct {
	ID                    int64
	MovieID               int64
	EndpointID            string
	DirectoryPath         string
	FilePath              string
	RemoteURL             string
	Quality               string
	QualityLabel          string
	QualityScore          int
	SubtitleLanguages     string
	CoverPath             string
	ThumbnailLowPath      string
	ThumbnailHighPath     string
	FramePaths            string
	Fingerprint           string
	VideoCodec            string
	VideoProfile          string
	VideoBitrate          int64
	VideoFramerate        float64
	VideoResolution       string
	VideoHDR              string
	VideoColorspace       string
	VideoChroma           string
	AudioTracks           string
	SubtitleTracks        string
	Chapters              string
	ContainerFormat       string
	OverallBitrate        int64
	DurationSeconds       float64
	AnalysisVersion       int
	AnalyzedAt            string
	ProcessingStatus      string
	ProcessingStartedAt   string
	ProcessingCompletedAt string
	CreatedAt             string
	UpdatedAt             string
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
// UpsertMovieTx inserts or updates a canonical movie row.
//
// It deliberately does NOT touch total_versions: that value is derived from
// movie_versions by RefreshTotalVersionsTx inside the same transaction that
// writes the version. Incrementing it here as well inflated the counter whenever
// the version write failed, and double-counted on every rescan.
func UpsertMovieTx(tx *sql.Tx, m MovieRow) (int64, error) {
	ts := now()

	var existingID int64
	err := tx.QueryRow(
		`SELECT id FROM movies WHERE canonical_title = ? AND COALESCE(year, 0) = COALESCE(?, 0) LIMIT 1`,
		m.CanonicalTitle, m.Year,
	).Scan(&existingID)

	if err == sql.ErrNoRows {
		res, err := tx.Exec(
			`INSERT INTO movies (canonical_title, original_title, alternative_titles, year, tmdb_id, imdb_id, tvdb_id,
			 plot, tagline, language, origin_country, genres, keywords, "cast", crew, actors, score_imdb,
			 score_rotten_tomatoes, score_metacritic, score_tmdb, runtime, certification, release_dates,
			 watch_providers, poster_path, backdrop_path, logo_path, clearart_path, discart_path,
			 local_poster_path, local_backdrop_path, local_logo_path, local_clearart_path, local_discart_path,
			 enrichment_status, enrichment_version, last_enriched_at, enrichment_sources, subtitle_languages,
			 quality, total_versions, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
			 ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.CanonicalTitle, m.OriginalTitle, m.AlternativeTitles, m.Year, m.TMDBID, m.IMDBID, m.TVDBID,
			m.Plot, m.Tagline, m.Language, m.OriginCountry, m.Genres, m.Keywords, m.Cast, m.Crew, m.Actors,
			m.ScoreIMDB, m.ScoreRottenTomatoes, m.ScoreMetacritic, m.ScoreTMDb, m.Runtime, m.Certification,
			m.ReleaseDates, m.WatchProviders, m.PosterPath, m.BackdropPath, m.LogoPath, m.ClearartPath,
			m.DiscartPath, m.LocalPosterPath, m.LocalBackdropPath, m.LocalLogoPath, m.LocalClearartPath,
			m.LocalDiscartPath, m.EnrichmentStatus, m.EnrichmentVersion, m.LastEnrichedAt,
			m.EnrichmentSources, m.SubtitleLanguages, m.Quality, m.TotalVersions, ts, ts,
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

	// Refresh every enrichment-derived column, not just a handful.
	//
	// This branch used to write nine columns, so the first insert decided almost every field
	// forever: a later enrichment run that found a poster, genres, cast, a runtime or another
	// source had its work silently discarded. That made re-enrichment close to a no-op for any
	// already-catalogued movie, and it is why an external provider's contribution never
	// appeared. It was found by chasing exactly that symptom.
	//
	// NULLIF(?, '') / NULLIF(?, 0) is the second half of the fix: COALESCE alone only guards
	// NULL, so an empty string from a provider that had nothing to say would overwrite a good
	// stored value with nothing. Absent means "no opinion", not "erase".
	if _, err := tx.Exec(
		`UPDATE movies SET
			canonical_title=COALESCE(NULLIF(?, ''), canonical_title),
			original_title=COALESCE(NULLIF(?, ''), original_title),
			alternative_titles=COALESCE(NULLIF(?, ''), alternative_titles),
			year=COALESCE(NULLIF(?, 0), year),
			tmdb_id=COALESCE(NULLIF(?, 0), tmdb_id),
			imdb_id=COALESCE(NULLIF(?, ''), imdb_id),
			tvdb_id=COALESCE(NULLIF(?, 0), tvdb_id),
			plot=COALESCE(NULLIF(?, ''), plot),
			tagline=COALESCE(NULLIF(?, ''), tagline),
			language=COALESCE(NULLIF(?, ''), language),
			origin_country=COALESCE(NULLIF(?, ''), origin_country),
			genres=COALESCE(NULLIF(?, ''), genres),
			keywords=COALESCE(NULLIF(?, ''), keywords),
			"cast"=COALESCE(NULLIF(?, ''), "cast"),
			crew=COALESCE(NULLIF(?, ''), crew),
			actors=COALESCE(NULLIF(?, ''), actors),
			score_imdb=COALESCE(NULLIF(?, 0), score_imdb),
			score_rotten_tomatoes=COALESCE(NULLIF(?, 0), score_rotten_tomatoes),
			score_metacritic=COALESCE(NULLIF(?, 0), score_metacritic),
			score_tmdb=COALESCE(NULLIF(?, 0), score_tmdb),
			runtime=COALESCE(NULLIF(?, 0), runtime),
			certification=COALESCE(NULLIF(?, ''), certification),
			release_dates=COALESCE(NULLIF(?, ''), release_dates),
			watch_providers=COALESCE(NULLIF(?, ''), watch_providers),
			poster_path=COALESCE(NULLIF(?, ''), poster_path),
			backdrop_path=COALESCE(NULLIF(?, ''), backdrop_path),
			logo_path=COALESCE(NULLIF(?, ''), logo_path),
			clearart_path=COALESCE(NULLIF(?, ''), clearart_path),
			discart_path=COALESCE(NULLIF(?, ''), discart_path),
			local_poster_path=COALESCE(NULLIF(?, ''), local_poster_path),
			local_backdrop_path=COALESCE(NULLIF(?, ''), local_backdrop_path),
			local_logo_path=COALESCE(NULLIF(?, ''), local_logo_path),
			local_clearart_path=COALESCE(NULLIF(?, ''), local_clearart_path),
			local_discart_path=COALESCE(NULLIF(?, ''), local_discart_path),
			enrichment_status=COALESCE(NULLIF(?, ''), enrichment_status),
			enrichment_version=COALESCE(NULLIF(?, 0), enrichment_version),
			last_enriched_at=COALESCE(NULLIF(?, ''), last_enriched_at),
			enrichment_sources=COALESCE(NULLIF(?, ''), enrichment_sources),
			subtitle_languages=COALESCE(NULLIF(?, ''), subtitle_languages),
			quality=COALESCE(NULLIF(?, ''), quality),
			updated_at=?
		 WHERE id = ?`,
		// total_versions is deliberately absent: it is derived by RefreshTotalVersionsTx, and
		// writing it here would let a stale count overwrite the truth.
		m.CanonicalTitle, m.OriginalTitle, m.AlternativeTitles, m.Year, m.TMDBID, m.IMDBID, m.TVDBID,
		m.Plot, m.Tagline, m.Language, m.OriginCountry, m.Genres, m.Keywords, m.Cast, m.Crew, m.Actors,
		m.ScoreIMDB, m.ScoreRottenTomatoes, m.ScoreMetacritic, m.ScoreTMDb, m.Runtime, m.Certification,
		m.ReleaseDates, m.WatchProviders, m.PosterPath, m.BackdropPath, m.LogoPath, m.ClearartPath,
		m.DiscartPath, m.LocalPosterPath, m.LocalBackdropPath, m.LocalLogoPath, m.LocalClearartPath,
		m.LocalDiscartPath, m.EnrichmentStatus, m.EnrichmentVersion, m.LastEnrichedAt,
		m.EnrichmentSources, m.SubtitleLanguages, m.Quality, ts, existingID,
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
			quality_label, quality_score, subtitle_languages, cover_path, thumbnail_low_path,
			thumbnail_high_path, frame_paths, video_codec, video_profile, video_bitrate,
			video_framerate, video_resolution, video_hdr, video_colorspace, video_chroma,
			audio_tracks, subtitle_tracks, chapters, container_format, overall_bitrate,
			duration_seconds, analysis_version, analyzed_at, fingerprint, processing_status,
			created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.MovieID, v.EndpointID, v.DirectoryPath, v.FilePath, v.RemoteURL, v.Quality,
		v.QualityLabel, v.QualityScore, v.SubtitleLanguages, v.CoverPath, v.ThumbnailLowPath,
		v.ThumbnailHighPath, v.FramePaths, v.VideoCodec, v.VideoProfile, v.VideoBitrate,
		v.VideoFramerate, v.VideoResolution, v.VideoHDR, v.VideoColorspace, v.VideoChroma,
		v.AudioTracks, v.SubtitleTracks, v.Chapters, v.ContainerFormat, v.OverallBitrate,
		v.DurationSeconds, v.AnalysisVersion, v.AnalyzedAt, v.Fingerprint, v.ProcessingStatus, ts, ts,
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

// VideoStreamRow represents one audio/video/subtitle/data stream of a version.
type VideoStreamRow struct {
	VersionID       int64
	StreamIndex     int
	StreamType      string
	CodecName       string
	CodecLongName   string
	Profile         string
	Level           string
	Width           int
	Height          int
	Bitrate         int64
	Framerate       float64
	Channels        int
	ChannelLayout   string
	SampleRate      int
	Language        string
	Title           string
	DefaultTrack    bool
	ForcedTrack     bool
	HearingImpaired bool
	PixFmt          string
	ColorSpace      string
	ColorPrimaries  string
	ColorTransfer   string
	HDRType         string
	DurationSeconds float64
	Tags            string
}

// InsertVideoStreamTx inserts a single stream row within an existing transaction.
func InsertVideoStreamTx(tx *sql.Tx, s VideoStreamRow) error {
	ts := now()
	_, err := tx.Exec(
		`INSERT INTO video_streams (version_id, stream_index, stream_type, codec_name, codec_long_name,
			profile, level, width, height, bitrate, framerate, channels, channel_layout, sample_rate,
			language, title, default_track, forced_track, hearing_impaired, pix_fmt, color_space,
			color_primaries, color_transfer, hdr_type, duration_seconds, tags, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.VersionID, s.StreamIndex, s.StreamType, s.CodecName, s.CodecLongName,
		s.Profile, s.Level, s.Width, s.Height, s.Bitrate, s.Framerate, s.Channels, s.ChannelLayout,
		s.SampleRate, s.Language, s.Title, s.DefaultTrack, s.ForcedTrack, s.HearingImpaired,
		s.PixFmt, s.ColorSpace, s.ColorPrimaries, s.ColorTransfer, s.HDRType, s.DurationSeconds,
		s.Tags, ts,
	)
	if err != nil {
		return fmt.Errorf("insert video stream %d: %w", s.StreamIndex, err)
	}
	return nil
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
		SELECT s.id, s.version_id, s.movie_id, COALESCE(s.language, ''), COALESCE(s.path, ''),
		       COALESCE(s.format, ''), s.created_at,
		       COALESCE(svm.match_confidence, 0), COALESCE(svm.match_reason, '')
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
		SELECT DISTINCT s.id, s.version_id, s.movie_id, COALESCE(s.language, ''), COALESCE(s.path, ''),
		       COALESCE(s.format, ''), s.created_at,
		       COALESCE(svm.match_confidence, 0), COALESCE(svm.match_reason, '')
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
//
// created_at is NOT NULL in the schema and must be supplied explicitly; omitting
// it makes every asset insert fail with a constraint error.
func InsertAssetTx(tx *sql.Tx, versionID int64, typ, filePath string, width, height, fileSize int, sha256Hex string) error {
	_, err := tx.Exec(
		// Idempotent: the unique index on (version_id, path) means a re-processed
		// version refreshes metadata instead of accumulating duplicate rows.
		`INSERT INTO assets (version_id, type, path, width, height, file_size, sha256, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(version_id, path) DO UPDATE SET
			type = excluded.type,
			width = excluded.width,
			height = excluded.height,
			file_size = excluded.file_size,
			sha256 = excluded.sha256`,
		versionID, typ, filePath, width, height, fileSize, sha256Hex, now(),
	)
	if err != nil {
		return fmt.Errorf("insert asset %q: %w", filePath, err)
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

// InsertVersion inserts a movie version row (non-transactional).
func InsertVersion(database *sql.DB, v VersionRow) (int64, error) {
	ts := now()
	res, err := database.Exec(
		`INSERT INTO movie_versions (movie_id, endpoint_id, directory_path, file_path, remote_url, quality,
			quality_label, quality_score, subtitle_languages, cover_path, thumbnail_low_path,
			thumbnail_high_path, frame_paths, video_codec, video_profile, video_bitrate,
			video_framerate, video_resolution, video_hdr, video_colorspace, video_chroma,
			audio_tracks, subtitle_tracks, chapters, container_format, overall_bitrate,
			duration_seconds, analysis_version, analyzed_at, fingerprint, processing_status,
			created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.MovieID, v.EndpointID, v.DirectoryPath, v.FilePath, v.RemoteURL, v.Quality,
		v.QualityLabel, v.QualityScore, v.SubtitleLanguages, v.CoverPath, v.ThumbnailLowPath,
		v.ThumbnailHighPath, v.FramePaths, v.VideoCodec, v.VideoProfile, v.VideoBitrate,
		v.VideoFramerate, v.VideoResolution, v.VideoHDR, v.VideoColorspace, v.VideoChroma,
		v.AudioTracks, v.SubtitleTracks, v.Chapters, v.ContainerFormat, v.OverallBitrate,
		v.DurationSeconds, v.AnalysisVersion, v.AnalyzedAt, v.Fingerprint, v.ProcessingStatus, ts, ts,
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
func InsertAsset(database *sql.DB, versionID int64, typ, filePath string, width, height, fileSize int, sha256Hex string) error {
	_, err := database.Exec(
		`INSERT INTO assets (version_id, type, path, width, height, file_size, sha256, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		versionID, typ, filePath, width, height, fileSize, sha256Hex, now(),
	)
	if err != nil {
		return fmt.Errorf("insert asset %q: %w", filePath, err)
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

// GetProcessingStatus returns the processing_status for a file path, or empty string if not found.
func GetProcessingStatus(database *sql.DB, filePath string) (string, error) {
	var status string
	err := database.QueryRow(
		`SELECT COALESCE(processing_status, '') FROM movie_versions WHERE file_path = ? ORDER BY id DESC LIMIT 1`,
		filePath,
	).Scan(&status)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query processing status: %w", err)
	}
	return status, nil
}

// GetProcessingStatusByFingerprint returns the processing_status for a fingerprint, or empty string if not found.
func GetProcessingStatusByFingerprint(database *sql.DB, fingerprint string) (string, error) {
	var status string
	err := database.QueryRow(
		`SELECT COALESCE(processing_status, '') FROM movie_versions WHERE fingerprint = ? ORDER BY id DESC LIMIT 1`,
		fingerprint,
	).Scan(&status)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query processing status by fingerprint: %w", err)
	}
	return status, nil
}

// UpdateProcessingStatus updates the processing_status for a version.
func UpdateProcessingStatus(database *sql.DB, versionID int64, status string) error {
	_, err := database.Exec(
		`UPDATE movie_versions SET processing_status = ? WHERE id = ?`,
		status, versionID,
	)
	if err != nil {
		return fmt.Errorf("update processing status: %w", err)
	}
	return nil
}

// CountVersionsByMovie returns version count for a movie.
func CountVersionsByMovie(database *sql.DB, movieID int64) (int, error) {
	var count int
	err := database.QueryRow(
		`SELECT COUNT(*) FROM movie_versions WHERE movie_id = ?`,
		movieID,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count versions by movie: %w", err)
	}
	return count, nil
}

// IncrementTotalVersions increments total_versions on a movie.
func IncrementTotalVersions(database *sql.DB, movieID int64) error {
	_, err := database.Exec(
		`UPDATE movies SET total_versions = total_versions + 1 WHERE id = ?`,
		movieID,
	)
	if err != nil {
		return fmt.Errorf("increment total_versions: %w", err)
	}
	return nil
}

// DeleteOrphanMovies removes movies that have no versions at all.
//
// Movie creation and version insertion happen in two short transactions so that
// asset generation does not hold the SQLite write lock. A hard interruption
// between them (timeout, SIGTERM) can therefore leave a movie row with no
// version and no assets. Nothing can reference such a row: assets and subtitles
// both reference a version. Removing them keeps "versions >= movies" true and
// lets the next scan re-create them cleanly.
func DeleteOrphanMovies(database *sql.DB) (int64, error) {
	res, err := database.Exec(`
		DELETE FROM movies
		WHERE id NOT IN (SELECT DISTINCT movie_id FROM movie_versions)`)
	if err != nil {
		return 0, fmt.Errorf("delete orphan movies: %w", err)
	}
	removed, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count orphan movies: %w", err)
	}
	return removed, nil
}

// UpdateProcessingStatusTx sets processing_status for a version inside a transaction.
func UpdateProcessingStatusTx(tx *sql.Tx, versionID int64, status string) error {
	_, err := tx.Exec(
		`UPDATE movie_versions SET processing_status = ?, updated_at = ? WHERE id = ?`,
		status, now(), versionID,
	)
	if err != nil {
		return fmt.Errorf("update processing status for version %d: %w", versionID, err)
	}
	return nil
}

// DeleteVersionDataForFileTx removes any existing version rows for a file, along
// with their dependent rows, so re-processing cannot create a duplicate version.
//
// Root cause it fixes: InsertVersionTx inserted unconditionally, so when a scan was
// interrupted after phase 2 the row stayed 'pending' with no children; the next
// scan saw "not complete" and inserted a SECOND row for the same file. A live
// catalogue had 13 such pairs (same fingerprint, one pending and empty, one
// complete and owning every child), and 13 movies had an inflated total_versions.
//
// Children are deleted first because the foreign keys are enforced and there is no
// ON DELETE CASCADE.
func DeleteVersionDataForFileTx(tx *sql.Tx, movieID int64, filePath string) (int64, error) {
	rows, err := tx.Query(
		`SELECT id FROM movie_versions WHERE movie_id = ? AND file_path = ?`, movieID, filePath)
	if err != nil {
		return 0, fmt.Errorf("find existing versions for %q: %w", filePath, err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan version id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate version ids: %w", err)
	}
	rows.Close()

	for _, id := range ids {
		if _, err := tx.Exec(`DELETE FROM subtitle_version_matches WHERE version_id = ?`, id); err != nil {
			return 0, fmt.Errorf("delete subtitle matches for version %d: %w", id, err)
		}
		if _, err := tx.Exec(`DELETE FROM subtitles WHERE version_id = ?`, id); err != nil {
			return 0, fmt.Errorf("delete subtitles for version %d: %w", id, err)
		}
		if _, err := tx.Exec(`DELETE FROM assets WHERE version_id = ?`, id); err != nil {
			return 0, fmt.Errorf("delete assets for version %d: %w", id, err)
		}
		if _, err := tx.Exec(`DELETE FROM video_streams WHERE version_id = ?`, id); err != nil {
			return 0, fmt.Errorf("delete streams for version %d: %w", id, err)
		}
		if _, err := tx.Exec(`DELETE FROM movie_versions WHERE id = ?`, id); err != nil {
			return 0, fmt.Errorf("delete version %d: %w", id, err)
		}
	}
	return int64(len(ids)), nil
}

// RefreshTotalVersionsTx recomputes movies.total_versions from the version table.
//
// A counter incremented on every upsert drifts as soon as a file is re-processed,
// so the authoritative count is always derived from movie_versions.
func RefreshTotalVersionsTx(tx *sql.Tx, movieID int64) error {
	_, err := tx.Exec(
		`UPDATE movies SET total_versions = (SELECT COUNT(*) FROM movie_versions WHERE movie_id = ?), updated_at = ?
		 WHERE id = ?`,
		movieID, now(), movieID,
	)
	if err != nil {
		return fmt.Errorf("refresh total_versions for movie %d: %w", movieID, err)
	}
	return nil
}

// UpdateMovieLocalArtworkTx stores the paths of locally generated artwork for a movie.
func UpdateMovieLocalArtworkTx(tx *sql.Tx, movieID int64, poster, backdrop, logo, clearart, discart string) error {
	_, err := tx.Exec(
		`UPDATE movies SET local_poster_path = COALESCE(NULLIF(?, ''), local_poster_path),
			local_backdrop_path = COALESCE(NULLIF(?, ''), local_backdrop_path),
			local_logo_path = COALESCE(NULLIF(?, ''), local_logo_path),
			local_clearart_path = COALESCE(NULLIF(?, ''), local_clearart_path),
			local_discart_path = COALESCE(NULLIF(?, ''), local_discart_path),
			updated_at = ?
		 WHERE id = ?`,
		poster, backdrop, logo, clearart, discart, now(), movieID,
	)
	if err != nil {
		return fmt.Errorf("update local artwork for movie %d: %w", movieID, err)
	}
	return nil
}

// now returns the current UTC time formatted for SQLite storage.
func now() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

// Open opens (or creates) the SQLite database at the given path with WAL mode.
func Open(dbPath string) (*sql.DB, error) {
	// The catalogue lives in a data directory that may not exist yet on a fresh
	// checkout or after a cleanup; without this, opening fails with the opaque
	// "unable to open database file (14)".
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create database directory %s: %w", dir, err)
		}
	}

	// PRAGMAs are per-connection, so setting them with a one-off Exec only
	// configures whichever pooled connection happened to serve that call. Driver
	// DSN pragmas are applied to every connection the pool opens.
	dsn := "file:" + dbPath +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=synchronous(NORMAL)"

	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", dbPath, err)
	}

	// SQLite allows a single writer; a small pool keeps read concurrency without
	// multiplying lock contention.
	database.SetMaxOpenConns(4)
	database.SetMaxIdleConns(4)

	// Fail fast on a bad path/permissions instead of at first use.
	if err := database.Ping(); err != nil {
		database.Close()
		return nil, fmt.Errorf("connect to database %s: %w", dbPath, err)
	}

	// Confirm the pragmas really landed, so a driver change cannot silently
	// reintroduce SQLITE_BUSY storms.
	var busyTimeout int
	if err := database.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		database.Close()
		return nil, fmt.Errorf("read busy timeout: %w", err)
	}
	if busyTimeout < 1000 {
		database.Close()
		return nil, fmt.Errorf("busy timeout is %dms, expected at least 1000ms", busyTimeout)
	}

	return database, nil
}

// Migrate runs the full schema DDL against the database.
//
// The unique index on assets(version_id, path) is created here rather than in the
// Schema constant because databases written by older builds can already contain
// duplicate rows; those are collapsed first, otherwise the index creation fails
// and the whole migration aborts.
func Migrate(database *sql.DB) error {
	if _, err := database.Exec(Schema); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}

	if err := dedupeAssets(database); err != nil {
		return err
	}

	if err := dedupeVersions(database); err != nil {
		return err
	}

	if err := relieveCertificationScores(database); err != nil {
		return err
	}

	if _, err := database.Exec(
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_assets_version_path ON assets(version_id, path)`,
	); err != nil {
		return fmt.Errorf("create unique assets index: %w", err)
	}

	// One version row per (movie, file): re-processing must replace, not append.
	if _, err := database.Exec(
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_versions_movie_path ON movie_versions(movie_id, file_path)`,
	); err != nil {
		return fmt.Errorf("create unique versions index: %w", err)
	}

	return nil
}

// relieveCertificationScores moves scores that were written into the certification column.
//
// movieRowFromMovie used to seed Certification from movie.Rating, so a film with no age rating
// kept a score like "6.6" there - and because the country lookup was guarded on the column being
// empty, the genuine rating could never replace it. 621 rows were affected in the live catalogue,
// and every one of them had score_imdb = 0, meaning the score existed nowhere else. Clearing the
// column would therefore have destroyed real data, so the value is MOVED instead.
//
// The test for "this is a score, not a certificate" is exact rather than heuristic: an age rating
// is never a decimal number. Values such as "18", "12", "R", "PG-13" and "TV-14" contain no dot
// and are left untouched, which matters because several of those are legitimate.
//
// It is idempotent: after the first run no row matches, so a second run does nothing.
func relieveCertificationScores(database *sql.DB) error {
	res, err := database.Exec(`
		UPDATE movies
		SET score_imdb = CAST(certification AS REAL)
		WHERE certification IS NOT NULL
		  AND certification <> ''
		  AND certification LIKE '%.%'
		  AND certification NOT GLOB '*[^0-9.]*'
		  AND length(certification) <= 4
		  AND COALESCE(score_imdb, 0) = 0`)
	if err != nil {
		return fmt.Errorf("move certification scores into score_imdb: %w", err)
	}
	moved, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows moved: %w", err)
	}

	if _, err := database.Exec(`
		UPDATE movies
		SET certification = NULL
		WHERE certification IS NOT NULL
		  AND certification <> ''
		  AND certification LIKE '%.%'
		  AND certification NOT GLOB '*[^0-9.]*'
		  AND length(certification) <= 4`); err != nil {
		return fmt.Errorf("clear certificate scores: %w", err)
	}

	if moved > 0 {
		slog.Info("moved scores out of the certification column", "rows", moved)
	}
	return nil
}

// dedupeVersions collapses duplicate version rows for the same (movie_id, file_path).
//
// Keeps the row that actually owns data: preferentially a 'complete' row, else the
// one with children, else the newest. Rows are only deleted when they have no
// dependent rows, so nothing can be orphaned.
func dedupeVersions(database *sql.DB) error {
	var exists int
	if err := database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='movie_versions'`,
	).Scan(&exists); err != nil {
		return fmt.Errorf("check movie_versions table: %w", err)
	}
	if exists == 0 {
		return nil
	}

	rows, err := database.Query(`
		SELECT movie_id, file_path FROM movie_versions
		GROUP BY movie_id, file_path HAVING COUNT(*) > 1`)
	if err != nil {
		return fmt.Errorf("find duplicate versions: %w", err)
	}
	type pair struct {
		movieID  int64
		filePath string
	}
	var pairs []pair
	for rows.Next() {
		var pr pair
		if err := rows.Scan(&pr.movieID, &pr.filePath); err != nil {
			rows.Close()
			return fmt.Errorf("scan duplicate version pair: %w", err)
		}
		pairs = append(pairs, pr)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate duplicate versions: %w", err)
	}
	rows.Close()

	for _, pr := range pairs {
		// Rank: complete first, then rows that own children, then newest.
		var keep int64
		err := database.QueryRow(`
			SELECT v.id FROM movie_versions v
			WHERE v.movie_id = ? AND v.file_path = ?
			ORDER BY (v.processing_status = 'complete') DESC,
			         (EXISTS (SELECT 1 FROM video_streams s WHERE s.version_id = v.id)) DESC,
			         (EXISTS (SELECT 1 FROM assets a WHERE a.version_id = v.id)) DESC,
			         v.id DESC
			LIMIT 1`, pr.movieID, pr.filePath).Scan(&keep)
		if err != nil {
			return fmt.Errorf("choose surviving version for %q: %w", pr.filePath, err)
		}
		res, err := database.Exec(`
			DELETE FROM movie_versions
			WHERE movie_id = ? AND file_path = ? AND id <> ?
			  AND NOT EXISTS (SELECT 1 FROM video_streams s WHERE s.version_id = movie_versions.id)
			  AND NOT EXISTS (SELECT 1 FROM assets a WHERE a.version_id = movie_versions.id)
			  AND NOT EXISTS (SELECT 1 FROM subtitles t WHERE t.version_id = movie_versions.id)`,
			pr.movieID, pr.filePath, keep)
		if err != nil {
			return fmt.Errorf("delete duplicate versions for %q: %w", pr.filePath, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			// total_versions counted the duplicates, so it must be reconciled or the
			// catalogue reports versions that were just deleted.
			if _, err := database.Exec(
				`UPDATE movies SET total_versions = (SELECT COUNT(*) FROM movie_versions WHERE movie_id = ?),
					updated_at = ? WHERE id = ?`, pr.movieID, now(), pr.movieID); err != nil {
				return fmt.Errorf("reconcile total_versions for movie %d: %w", pr.movieID, err)
			}
		}
	}
	return nil
}

// dedupeAssets collapses duplicate (version_id, path) asset rows, keeping the
// most recently created row for each pair.
func dedupeAssets(database *sql.DB) error {
	var exists int
	if err := database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='assets'`,
	).Scan(&exists); err != nil {
		return fmt.Errorf("check assets table: %w", err)
	}
	if exists == 0 {
		return nil
	}

	_, err := database.Exec(`
		DELETE FROM assets
		WHERE id NOT IN (
			SELECT MAX(id) FROM assets GROUP BY version_id, path
		)`)
	if err != nil {
		return fmt.Errorf("dedupe assets: %w", err)
	}
	return nil
}

// Reset deletes all data from the catalogue tables but keeps the schema.
//
// Tables are deleted only if they exist: provider_state and provider_events are
// created lazily by ProviderStateManager.EnsureTables, so a database that has
// never run the LLM/provider path would otherwise fail the whole reset.
func Reset(database *sql.DB) error {
	// Child tables before parents so foreign keys stay satisfied.
	tables := []string{
		"video_streams",
		"subtitle_version_matches",
		"assets",
		"subtitles",
		"movie_versions",
		"movies",
		"scan_state",
		"scan_logs",
		"provider_events",
		"provider_state",
	}

	tx, err := database.Begin()
	if err != nil {
		return fmt.Errorf("begin reset transaction: %w", err)
	}
	defer tx.Rollback()

	for _, table := range tables {
		var count int
		err := tx.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&count)
		if err != nil {
			return fmt.Errorf("check table %s exists: %w", table, err)
		}
		if count == 0 {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM ` + table); err != nil {
			return fmt.Errorf("delete from %s: %w", table, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reset: %w", err)
	}
	return nil
}

// Stats returns basic catalogue statistics.
func Stats(database *sql.DB) (map[string]int64, error) {
	stats := make(map[string]int64)

	var count int64
	queries := []string{
		"SELECT COUNT(*) FROM movies",
		"SELECT COUNT(*) FROM movie_versions",
		"SELECT COUNT(*) FROM subtitles",
		"SELECT COUNT(*) FROM assets",
		"SELECT COUNT(*) FROM scan_state",
	}
	labels := []string{"movies", "versions", "subtitles", "assets", "scan_states"}

	for i, q := range queries {
		if err := database.QueryRow(q).Scan(&count); err != nil {
			return nil, fmt.Errorf("query stats %s: %w", labels[i], err)
		}
		stats[labels[i]] = count
	}

	return stats, nil
}
