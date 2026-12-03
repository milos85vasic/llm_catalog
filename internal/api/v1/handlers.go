package v1

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"llm-catalog/internal/db"
)

// MovieListItem represents a movie in list responses.
type MovieListItem struct {
	ID                  int64   `json:"id"`
	CanonicalTitle      string  `json:"canonical_title"`
	Year                int     `json:"year"`
	TMDBID              int     `json:"tmdb_id"`
	IMDBID              string  `json:"imdb_id"`
	TotalVersions       int     `json:"total_versions"`
	Plot                string  `json:"plot"`
	PosterPath          string  `json:"poster_path"`
	BackdropPath        string  `json:"backdrop_path"`
	ScoreIMDB           float64 `json:"score_imdb"`
	ScoreRottenTomatoes int     `json:"score_rotten_tomatoes"`
	ScoreMetacritic     int     `json:"score_metacritic"`
	EnrichmentStatus    string  `json:"enrichment_status"`
}

// ProviderStateInfo represents provider status for admin monitoring.
type ProviderStateInfo struct {
	ProviderName        string  `json:"provider_name"`
	State               string  `json:"state"`
	CooldownUntil       string  `json:"cooldown_until"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	LastErrorCode       *int    `json:"last_error_code,omitempty"`
	LastErrorMessage    string  `json:"last_error_message,omitempty"`
	LastSuccessAt       *string `json:"last_success_at,omitempty"`
	LastFailureAt       *string `json:"last_failure_at,omitempty"`
	RetryCount          int     `json:"retry_count"`
}

// VersionInfo represents a version in responses.
type VersionInfo struct {
	ID                int64   `json:"id"`
	MovieID           int64   `json:"movie_id"`
	EndpointID        string  `json:"endpoint_id"`
	DirectoryPath     string  `json:"directory_path"`
	FilePath          string  `json:"file_path"`
	RemoteURL         string  `json:"remote_url"`
	Quality           string  `json:"quality"`
	QualityLabel      string  `json:"quality_label"`
	QualityScore      int     `json:"quality_score"`
	SubtitleLanguages string  `json:"subtitle_languages"`
	CoverPath         string  `json:"cover_path"`
	ThumbnailLowPath  string  `json:"thumbnail_low_path"`
	ThumbnailHighPath string  `json:"thumbnail_high_path"`
	FramePaths        string  `json:"frame_paths"`
	VideoCodec        string  `json:"video_codec"`
	VideoProfile      string  `json:"video_profile"`
	VideoBitrate      int64   `json:"video_bitrate"`
	VideoFramerate    float64 `json:"video_framerate"`
	VideoResolution   string  `json:"video_resolution"`
	VideoHDR          string  `json:"video_hdr"`
	ContainerFormat   string  `json:"container_format"`
	OverallBitrate    int64   `json:"overall_bitrate"`
	DurationSeconds   float64 `json:"duration_seconds"`
	Fingerprint       string  `json:"fingerprint"`
	ProcessingStatus  string  `json:"processing_status"`
	AnalyzedAt        *string `json:"analyzed_at"`
}

// StreamInfo represents a stream in responses.
type StreamInfo struct {
	Index           int     `json:"index"`
	StreamType      string  `json:"stream_type"`
	CodecName       string  `json:"codec_name"`
	CodecLongName   string  `json:"codec_long_name"`
	Profile         string  `json:"profile"`
	Level           string  `json:"level"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	Bitrate         int64   `json:"bitrate"`
	Framerate       float64 `json:"framerate"`
	Channels        int     `json:"channels"`
	ChannelLayout   string  `json:"channel_layout"`
	SampleRate      int     `json:"sample_rate"`
	Language        string  `json:"language"`
	Title           string  `json:"title"`
	DefaultTrack    bool    `json:"default_track"`
	ForcedTrack     bool    `json:"forced_track"`
	HearingImpaired bool    `json:"hearing_impaired"`
	PixFmt          string  `json:"pix_fmt"`
	ColorSpace      string  `json:"color_space"`
	ColorPrimaries  string  `json:"color_primaries"`
	ColorTransfer   string  `json:"color_transfer"`
	HDRType         string  `json:"hdr_type"`
	DurationSeconds float64 `json:"duration_seconds"`
}

// CastMember represents a cast member.
type CastMember struct {
	Name        string `json:"name"`
	Character   string `json:"character"`
	Order       int    `json:"order"`
	ProfilePath string `json:"profile_path"`
}

// CrewMember represents a crew member.
type CrewMember struct {
	Name        string `json:"name"`
	Department  string `json:"department"`
	Job         string `json:"job"`
	ProfilePath string `json:"profile_path"`
}

// MovieDetail represents a full movie with versions.
type MovieDetail struct {
	ID                  int64         `json:"id"`
	CanonicalTitle      string        `json:"canonical_title"`
	OriginalTitle       string        `json:"original_title"`
	Year                int           `json:"year"`
	TMDBID              int           `json:"tmdb_id"`
	IMDBID              string        `json:"imdb_id"`
	Plot                string        `json:"plot"`
	Tagline             string        `json:"tagline"`
	Language            string        `json:"language"`
	OriginCountry       []string      `json:"origin_country"`
	Genres              []string      `json:"genres"`
	Keywords            []string      `json:"keywords"`
	Cast                []CastMember  `json:"cast"`
	Crew                []CrewMember  `json:"crew"`
	Actors              string        `json:"actors"`
	ScoreIMDB           float64       `json:"score_imdb"`
	ScoreRottenTomatoes int           `json:"score_rotten_tomatoes"`
	ScoreMetacritic     int           `json:"score_metacritic"`
	ScoreTMDb           float64       `json:"score_tmdb"`
	Runtime             int           `json:"runtime"`
	Certification       string        `json:"certification"`
	PosterPath          string        `json:"poster_path"`
	BackdropPath        string        `json:"backdrop_path"`
	LogoPath            string        `json:"logo_path"`
	ClearartPath        string        `json:"clearart_path"`
	DiscartPath         string        `json:"discart_path"`
	ReleaseDate         string        `json:"release_date"`
	TotalVersions       int           `json:"total_versions"`
	EnrichmentStatus    string        `json:"enrichment_status"`
	EnrichmentVersion   int           `json:"enrichment_version"`
	LastEnrichedAt      string        `json:"last_enriched_at"`
	EnrichmentSources   []string      `json:"enrichment_sources"`
	Versions            []VersionInfo `json:"versions"`
}

// CatalogStats represents catalogue statistics.
type CatalogStats struct {
	MovieCount         int `json:"movie_count"`
	VersionCount       int `json:"version_count"`
	CompleteMovies     int `json:"complete_movies"`
	IncompleteMovies   int `json:"incomplete_movies"`
	CompleteVersions   int `json:"complete_versions"`
	IncompleteVersions int `json:"incomplete_versions"`
	MissingCovers      int `json:"missing_covers"`
	MissingPosters     int `json:"missing_posters"`
	APIKeysConfigured  int `json:"api_keys_configured"`
}

// HandleListMovies returns paginated list of movies.
func HandleListMovies(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, _ := strconv.Atoi(c.Query("limit"))
		if limit <= 0 {
			limit = 50
		}
		offset, _ := strconv.Atoi(c.Query("offset"))
		if offset < 0 {
			offset = 0
		}

		rows, err := database.Query(
			`SELECT id, canonical_title, COALESCE(year, 0), COALESCE(tmdb_id, 0), COALESCE(imdb_id, ''),
			 COALESCE(total_versions, 0), COALESCE(plot, ''), COALESCE(poster_path, ''),
			 COALESCE(backdrop_path, ''), COALESCE(score_imdb, 0), COALESCE(score_rotten_tomatoes, 0),
			 COALESCE(score_metacritic, 0), COALESCE(enrichment_status, '')
			 FROM movies ORDER BY canonical_title LIMIT ? OFFSET ?`,
			limit, offset,
		)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		defer rows.Close()

		var movies []MovieListItem
		for rows.Next() {
			var m MovieListItem
			if err := rows.Scan(&m.ID, &m.CanonicalTitle, &m.Year, &m.TMDBID, &m.IMDBID,
				&m.TotalVersions, &m.Plot, &m.PosterPath, &m.BackdropPath,
				&m.ScoreIMDB, &m.ScoreRottenTomatoes, &m.ScoreMetacritic, &m.EnrichmentStatus); err != nil {
				respondInternalError(c, err)
				return
			}
			movies = append(movies, m)
		}

		// A mid-iteration failure must not be reported as a successful, truncated list.
		if err := rows.Err(); err != nil {
			respondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"movies": movies,
			"count":  len(movies),
			"limit":  limit,
			"offset": offset,
		})
	}
}

// HandleGetMovie returns full details for a movie.
func HandleGetMovie(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Param("id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid movie id"})
			return
		}

		var m MovieDetail
		var genresJSON, keywordsJSON, castJSON, crewJSON, enrichmentSourcesJSON string
		var originCountryJSON string
		// COALESCE keeps nullable columns from failing the scan: the schema allows NULL
		// for every metadata column, and Scan cannot convert NULL into a Go value.
		err = database.QueryRow(
			`SELECT id, canonical_title, COALESCE(original_title, ''), COALESCE(year, 0),
			 COALESCE(tmdb_id, 0), COALESCE(imdb_id, ''), COALESCE(plot, ''), COALESCE(tagline, ''),
			 COALESCE(language, ''), COALESCE(origin_country, ''),
			 COALESCE(genres, ''), COALESCE(keywords, ''), COALESCE("cast", ''),
			 COALESCE(crew, ''), COALESCE(actors, ''), COALESCE(score_imdb, 0),
			 COALESCE(score_rotten_tomatoes, 0), COALESCE(score_metacritic, 0), COALESCE(score_tmdb, 0),
			 COALESCE(runtime, 0), COALESCE(certification, ''), COALESCE(release_dates, ''),
			 COALESCE(poster_path, ''), COALESCE(backdrop_path, ''), COALESCE(logo_path, ''),
			 COALESCE(clearart_path, ''), COALESCE(discart_path, ''), COALESCE(total_versions, 0),
			 COALESCE(enrichment_status, ''), COALESCE(enrichment_version, 0),
			 COALESCE(last_enriched_at, ''), COALESCE(enrichment_sources, '')
			 FROM movies WHERE id = ?`,
			id,
		).Scan(&m.ID, &m.CanonicalTitle, &m.OriginalTitle, &m.Year, &m.TMDBID, &m.IMDBID,
			&m.Plot, &m.Tagline, &m.Language, &originCountryJSON,
			&genresJSON, &keywordsJSON, &castJSON, &crewJSON,
			&m.Actors, &m.ScoreIMDB, &m.ScoreRottenTomatoes, &m.ScoreMetacritic,
			&m.ScoreTMDb, &m.Runtime, &m.Certification, &m.ReleaseDate, &m.PosterPath,
			&m.BackdropPath, &m.LogoPath, &m.ClearartPath, &m.DiscartPath, &m.TotalVersions,
			&m.EnrichmentStatus, &m.EnrichmentVersion, &m.LastEnrichedAt,
			&enrichmentSourcesJSON,
		)
		if err == sql.ErrNoRows {
			c.JSON(http.StatusNotFound, gin.H{"error": "movie not found"})
			return
		}
		if err != nil {
			respondInternalError(c, err)
			return
		}

		// Parse JSON fields from SQLite text columns
		//
		// origin_country was declared on MovieDetail and in the OpenAPI contract but never
		// selected here, so the API advertised a field it always sent as null - which a
		// generated client expecting an array would choke on. The column existed all along.
		if err := json.Unmarshal([]byte(originCountryJSON), &m.OriginCountry); err != nil {
			m.OriginCountry = []string{}
		}
		if m.OriginCountry == nil {
			// An absent value is an empty list, never null: the contract says array.
			m.OriginCountry = []string{}
		}
		if err := json.Unmarshal([]byte(genresJSON), &m.Genres); err != nil {
			m.Genres = []string{}
		}
		if err := json.Unmarshal([]byte(keywordsJSON), &m.Keywords); err != nil {
			m.Keywords = []string{}
		}
		if err := json.Unmarshal([]byte(castJSON), &m.Cast); err != nil {
			m.Cast = []CastMember{}
		}
		if err := json.Unmarshal([]byte(crewJSON), &m.Crew); err != nil {
			m.Crew = []CrewMember{}
		}
		if err := json.Unmarshal([]byte(enrichmentSourcesJSON), &m.EnrichmentSources); err != nil {
			m.EnrichmentSources = []string{}
		}

		// Get versions
		rows, err := database.Query(
			`SELECT id, movie_id, endpoint_id, directory_path, file_path, remote_url,
			 quality, quality_label, quality_score, subtitle_languages, cover_path,
			 thumbnail_low_path, thumbnail_high_path, frame_paths, video_codec,
			 video_profile, video_bitrate, video_framerate, video_resolution, video_hdr,
			 container_format, overall_bitrate, duration_seconds, fingerprint,
			 processing_status, analyzed_at
			 FROM movie_versions WHERE movie_id = ? ORDER BY file_path`,
			id,
		)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		defer rows.Close()

		for rows.Next() {
			var v VersionInfo
			if err := rows.Scan(&v.ID, &v.MovieID, &v.EndpointID, &v.DirectoryPath,
				&v.FilePath, &v.RemoteURL, &v.Quality, &v.QualityLabel, &v.QualityScore,
				&v.SubtitleLanguages, &v.CoverPath, &v.ThumbnailLowPath, &v.ThumbnailHighPath,
				&v.FramePaths, &v.VideoCodec, &v.VideoProfile, &v.VideoBitrate,
				&v.VideoFramerate, &v.VideoResolution, &v.VideoHDR, &v.ContainerFormat,
				&v.OverallBitrate, &v.DurationSeconds, &v.Fingerprint, &v.ProcessingStatus,
				&v.AnalyzedAt,
			); err != nil {
				respondInternalError(c, err)
				return
			}
			m.Versions = append(m.Versions, v)
		}

		// A mid-iteration failure must not be reported as a successful, truncated list.
		if err := rows.Err(); err != nil {
			respondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, m)
	}
}

// HandleGetMovieVersions returns versions for a movie.
func HandleGetMovieVersions(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Param("id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid movie id"})
			return
		}

		rows, err := database.Query(
			`SELECT id, movie_id, endpoint_id, directory_path, file_path, remote_url,
			 quality, quality_label, quality_score, subtitle_languages, cover_path,
			 thumbnail_low_path, thumbnail_high_path, frame_paths, video_codec,
			 video_profile, video_bitrate, video_framerate, video_resolution, video_hdr,
			 container_format, overall_bitrate, duration_seconds, fingerprint,
			 processing_status, analyzed_at
			 FROM movie_versions WHERE movie_id = ? ORDER BY file_path`,
			id,
		)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		defer rows.Close()

		var versions []VersionInfo
		for rows.Next() {
			var v VersionInfo
			if err := rows.Scan(&v.ID, &v.MovieID, &v.EndpointID, &v.DirectoryPath,
				&v.FilePath, &v.RemoteURL, &v.Quality, &v.QualityLabel, &v.QualityScore,
				&v.SubtitleLanguages, &v.CoverPath, &v.ThumbnailLowPath, &v.ThumbnailHighPath,
				&v.FramePaths, &v.VideoCodec, &v.VideoProfile, &v.VideoBitrate,
				&v.VideoFramerate, &v.VideoResolution, &v.VideoHDR, &v.ContainerFormat,
				&v.OverallBitrate, &v.DurationSeconds, &v.Fingerprint, &v.ProcessingStatus,
				&v.AnalyzedAt,
			); err != nil {
				respondInternalError(c, err)
				return
			}
			versions = append(versions, v)
		}

		// A mid-iteration failure must not be reported as a successful, truncated list.
		if err := rows.Err(); err != nil {
			respondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"versions": versions,
			"count":    len(versions),
		})
	}
}

// HandleGetVersion returns a single version.
func HandleGetVersion(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Param("id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid version id"})
			return
		}

		var v VersionInfo
		err = database.QueryRow(
			`SELECT id, movie_id, endpoint_id, directory_path, file_path, remote_url,
			 quality, quality_label, quality_score, subtitle_languages, cover_path,
			 thumbnail_low_path, thumbnail_high_path, frame_paths, video_codec,
			 video_profile, video_bitrate, video_framerate, video_resolution, video_hdr,
			 container_format, overall_bitrate, duration_seconds, fingerprint,
			 processing_status, analyzed_at
			 FROM movie_versions WHERE id = ?`,
			id,
		).Scan(&v.ID, &v.MovieID, &v.EndpointID, &v.DirectoryPath,
			&v.FilePath, &v.RemoteURL, &v.Quality, &v.QualityLabel, &v.QualityScore,
			&v.SubtitleLanguages, &v.CoverPath, &v.ThumbnailLowPath, &v.ThumbnailHighPath,
			&v.FramePaths, &v.VideoCodec, &v.VideoProfile, &v.VideoBitrate,
			&v.VideoFramerate, &v.VideoResolution, &v.VideoHDR, &v.ContainerFormat,
			&v.OverallBitrate, &v.DurationSeconds, &v.Fingerprint, &v.ProcessingStatus,
			&v.AnalyzedAt,
		)
		if err == sql.ErrNoRows {
			c.JSON(http.StatusNotFound, gin.H{"error": "version not found"})
			return
		}
		if err != nil {
			respondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, v)
	}
}

// HandleGetVersionStreams returns streams for a version.
func HandleGetVersionStreams(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Param("id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid version id"})
			return
		}

		rows, err := database.Query(
			`SELECT stream_index, stream_type, codec_name, codec_long_name, profile, level,
			 width, height, bitrate, framerate, channels, channel_layout, sample_rate,
			 language, title, default_track, forced_track, hearing_impaired,
			 pix_fmt, color_space, color_primaries, color_transfer, hdr_type,
			 duration_seconds, tags
			 FROM video_streams WHERE version_id = ? ORDER BY stream_type, stream_index`,
			id,
		)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		defer rows.Close()

		var streams []StreamInfo
		for rows.Next() {
			var s StreamInfo
			var tags string
			if err := rows.Scan(&s.Index, &s.StreamType, &s.CodecName, &s.CodecLongName,
				&s.Profile, &s.Level, &s.Width, &s.Height, &s.Bitrate, &s.Framerate,
				&s.Channels, &s.ChannelLayout, &s.SampleRate, &s.Language, &s.Title,
				&s.DefaultTrack, &s.ForcedTrack, &s.HearingImpaired, &s.PixFmt,
				&s.ColorSpace, &s.ColorPrimaries, &s.ColorTransfer, &s.HDRType,
				&s.DurationSeconds, &tags,
			); err != nil {
				respondInternalError(c, err)
				return
			}
			streams = append(streams, s)
		}

		// A mid-iteration failure must not be reported as a successful, truncated list.
		if err := rows.Err(); err != nil {
			respondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"streams": streams,
			"count":   len(streams),
		})
	}
}

// HandleSearchMovies searches movies by query.
func HandleSearchMovies(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		q := c.Query("q")
		if q == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "missing query parameter q"})
			return
		}
		limit, _ := strconv.Atoi(c.Query("limit"))
		if limit <= 0 {
			limit = 20
		}

		// The wildcards are added in SQL around a bound parameter, so the query
		// text is a constant and the user's input is never concatenated into it.
		rows, err := database.Query(
			`SELECT id, canonical_title, COALESCE(year, 0), COALESCE(tmdb_id, 0), COALESCE(imdb_id, ''),
			 COALESCE(total_versions, 0), COALESCE(plot, ''), COALESCE(poster_path, ''),
			 COALESCE(backdrop_path, ''), COALESCE(score_imdb, 0), COALESCE(score_rotten_tomatoes, 0),
			 COALESCE(score_metacritic, 0), COALESCE(enrichment_status, '')
			 FROM movies
			 WHERE canonical_title LIKE '%' || ? || '%' OR plot LIKE '%' || ? || '%'
			 ORDER BY canonical_title LIMIT ?`,
			q, q, limit,
		)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		defer rows.Close()

		var movies []MovieListItem
		for rows.Next() {
			var m MovieListItem
			if err := rows.Scan(&m.ID, &m.CanonicalTitle, &m.Year, &m.TMDBID, &m.IMDBID,
				&m.TotalVersions, &m.Plot, &m.PosterPath, &m.BackdropPath,
				&m.ScoreIMDB, &m.ScoreRottenTomatoes, &m.ScoreMetacritic, &m.EnrichmentStatus); err != nil {
				respondInternalError(c, err)
				return
			}
			movies = append(movies, m)
		}

		// A mid-iteration failure must not be reported as a successful, truncated list.
		if err := rows.Err(); err != nil {
			respondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"query":  q,
			"movies": movies,
			"count":  len(movies),
		})
	}
}

// respondInternalError logs the real cause and returns a generic message.
//
// Handlers used to write err.Error() straight into the JSON body, which leaked SQL
// statements, table and column names, and filesystem paths to any client. The detail
// belongs in the server log, not the response.
func respondInternalError(c *gin.Context, err error) {
	slog.Error("api request failed",
		"method", c.Request.Method,
		"path", c.Request.URL.Path,
		"error", err,
	)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
}

// resolveLocalAsset validates a stored asset path before it is served.
//
// The value comes from the database, but it is not trusted: logo_path/clearart_path/
// discart_path hold remote Fanart.tv URLs, and any absolute path that ended up in a
// row used to be handed straight to c.File(), which is an arbitrary local file read.
// Only a clean, absolute path that lives inside assetsRoot is served.
func resolveLocalAsset(assetsRoot, stored string) (string, error) {
	if stored == "" {
		return "", fmt.Errorf("empty asset path")
	}
	if strings.Contains(stored, "://") {
		return "", fmt.Errorf("asset is a remote URL, not a local file")
	}
	if !filepath.IsAbs(stored) || filepath.Clean(stored) != stored {
		return "", fmt.Errorf("asset path is not a clean absolute path")
	}
	root := filepath.Clean(assetsRoot)
	if root == "" || root == "." {
		return "", fmt.Errorf("assets root is not configured")
	}
	rel, err := filepath.Rel(root, stored)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("asset path escapes the assets root")
	}
	return stored, nil
}

// HandleCover serves cover artwork for a movie.
func HandleCover(database *sql.DB, assetsRoot string) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Param("movie_id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid movie id"})
			return
		}

		var coverPath string
		err = database.QueryRow(
			`SELECT mv.cover_path FROM movie_versions mv
			 JOIN movies m ON mv.movie_id = m.id
			 WHERE m.id = ? AND mv.cover_path != ''
			 LIMIT 1`,
			id,
		).Scan(&coverPath)
		if err == sql.ErrNoRows {
			c.JSON(http.StatusNotFound, gin.H{"error": "no cover for this movie"})
			return
		}
		if err != nil {
			respondInternalError(c, err)
			return
		}

		localPath, rerr := resolveLocalAsset(assetsRoot, coverPath)
		if rerr != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "cover file is not available locally"})
			return
		}
		if _, statErr := os.Stat(localPath); statErr != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "cover file is missing on disk"})
			return
		}
		c.File(localPath)
	}
}

// HandleArtwork serves artwork (logo, clearart, discart) for a movie.
func HandleArtwork(database *sql.DB, assetsRoot string) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Param("movie_id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid movie id"})
			return
		}
		artType := c.Param("type")

		var path string
		switch artType {
		case "logo":
			err = database.QueryRow(`SELECT logo_path FROM movies WHERE id = ? AND logo_path != ''`, id).Scan(&path)
		case "clearart":
			err = database.QueryRow(`SELECT clearart_path FROM movies WHERE id = ? AND clearart_path != ''`, id).Scan(&path)
		case "discart":
			err = database.QueryRow(`SELECT discart_path FROM movies WHERE id = ? AND discart_path != ''`, id).Scan(&path)
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid art type"})
			return
		}
		if err == sql.ErrNoRows {
			c.JSON(http.StatusNotFound, gin.H{"error": "no artwork for this movie"})
			return
		}
		if err != nil {
			respondInternalError(c, err)
			return
		}

		localPath, rerr := resolveLocalAsset(assetsRoot, path)
		if rerr != nil {
			// Fanart.tv artwork is stored as a remote URL, so there is usually no
			// local file for this type; say so instead of serving the URL as a path.
			c.JSON(http.StatusNotFound, gin.H{"error": "artwork file is not available locally"})
			return
		}
		if _, statErr := os.Stat(localPath); statErr != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "artwork file is missing on disk"})
			return
		}
		c.File(localPath)
	}
}

// HandleReprocessMovie triggers re-processing of an individual movie.
func HandleReprocessMovie(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		idStr := c.Param("id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid movie id"})
			return
		}

		// The movie must exist: without this check an unknown id silently returns 200.
		var exists int
		if err := database.QueryRow(`SELECT COUNT(*) FROM movies WHERE id = ?`, id).Scan(&exists); err != nil {
			respondInternalError(c, err)
			return
		}
		if exists == 0 {
			c.JSON(http.StatusNotFound, gin.H{"error": "movie not found"})
			return
		}

		// Get versions for this movie
		rows, err := database.Query(
			`SELECT id FROM movie_versions WHERE movie_id = ?`,
			id,
		)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		defer rows.Close()

		var versionIDs []int64
		for rows.Next() {
			var vid int64
			if err := rows.Scan(&vid); err != nil {
				respondInternalError(c, err)
				return
			}
			versionIDs = append(versionIDs, vid)

			// Reset processing status to pending
			_, err = database.Exec(
				`UPDATE movie_versions SET processing_status = 'pending', analyzed_at = '' WHERE id = ?`,
				vid,
			)
			if err != nil {
				slog.Warn("failed to reset processing status", "version_id", vid, "error", err)
			}
		}

		// A mid-iteration failure must not be reported as a successful, truncated list.
		if err := rows.Err(); err != nil {
			respondInternalError(c, err)
			return
		}

		// Reset movie enrichment status
		_, err = database.Exec(
			`UPDATE movies SET enrichment_status = 'pending', last_enriched_at = '' WHERE id = ?`,
			id,
		)
		if err != nil {
			respondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"movie_id":       id,
			"status":         "reprocessing_queued",
			"versions_reset": len(versionIDs),
			"message":        "Movie queued for re-processing. Run catalog-scan scan to process.",
		})
	}
}

// HandleStats returns catalogue statistics.
func HandleStats(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var stats CatalogStats

		// Movie counts
		database.QueryRow(`SELECT COUNT(*) FROM movies`).Scan(&stats.MovieCount)
		database.QueryRow(`SELECT COUNT(*) FROM movies WHERE enrichment_status = 'complete'`).Scan(&stats.CompleteMovies)
		database.QueryRow(`SELECT COUNT(*) FROM movies WHERE enrichment_status != 'complete' OR enrichment_status IS NULL`).Scan(&stats.IncompleteMovies)

		// Version counts
		database.QueryRow(`SELECT COUNT(*) FROM movie_versions`).Scan(&stats.VersionCount)
		database.QueryRow(`SELECT COUNT(*) FROM movie_versions WHERE processing_status = 'complete'`).Scan(&stats.CompleteVersions)
		database.QueryRow(`SELECT COUNT(*) FROM movie_versions WHERE processing_status != 'complete' OR processing_status IS NULL`).Scan(&stats.IncompleteVersions)

		// Missing covers/posters
		database.QueryRow(`SELECT COUNT(*) FROM movie_versions WHERE cover_path IS NULL OR cover_path = ''`).Scan(&stats.MissingCovers)
		database.QueryRow(`SELECT COUNT(*) FROM movies WHERE poster_path IS NULL OR poster_path = ''`).Scan(&stats.MissingPosters)

		// API keys configured (approximate)
		stats.APIKeysConfigured = 4 // TMDB, OMDB, Fanart.tv, Watchmode, Trakt

		c.JSON(http.StatusOK, stats)
	}
}

// HandleProviderStates returns provider status for admin monitoring.
func HandleProviderStates(database *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		psm := db.NewProviderStateManager(database)
		states, err := psm.GetAllProviderStates()
		if err != nil {
			respondInternalError(c, err)
			return
		}

		var items []ProviderStateInfo
		for _, ps := range states {
			var lastSuccessAt, lastFailureAt *string
			if ps.LastSuccessAt != nil {
				s := ps.LastSuccessAt.Format(time.RFC3339)
				lastSuccessAt = &s
			}
			if ps.LastFailureAt != nil {
				s := ps.LastFailureAt.Format(time.RFC3339)
				lastFailureAt = &s
			}

			items = append(items, ProviderStateInfo{
				ProviderName:        ps.ProviderName,
				State:               ps.State,
				CooldownUntil:       ps.CooldownUntil.Format(time.RFC3339),
				ConsecutiveFailures: ps.ConsecutiveFailures,
				LastErrorCode:       ps.LastErrorCode,
				LastErrorMessage:    ps.LastErrorMessage,
				LastSuccessAt:       lastSuccessAt,
				LastFailureAt:       lastFailureAt,
				RetryCount:          ps.RetryCount,
			})
		}

		c.JSON(http.StatusOK, items)
	}
}
