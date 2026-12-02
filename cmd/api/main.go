package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"

	"llm-catalog/internal/assets"
	"llm-catalog/internal/config"
)

// APIServer serves the movie catalogue over HTTP and resizes cover assets on demand.
type APIServer struct {
	db    *sql.DB
	cfg   *config.Config
	ast   *assets.Manager
	cache map[string][]byte // simple in-memory cache for resized images
}

func main() {
	cfg, err := config.Load("config.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}

	database, err := openDB(cfg.Database.Path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to open database: %v\n", err)
		os.Exit(1)
	}
	defer database.Close()

	ast := assets.NewManager(cfg.Assets)

	srv := &APIServer{
		db:    database,
		cfg:   cfg,
		ast:   ast,
		cache: make(map[string][]byte),
	}

	mux := http.NewServeMux()

	// Movie endpoints
	mux.HandleFunc("GET /api/movies", srv.handleListMovies)
	mux.HandleFunc("GET /api/movies/{id}", srv.handleGetMovie)
	mux.HandleFunc("GET /api/search", srv.handleSearchMovies)

	// Version endpoints
	mux.HandleFunc("GET /api/versions/{id}", srv.handleGetVersion)

	// Asset endpoints
	mux.HandleFunc("GET /api/covers/{version_id}", srv.handleCover)
	mux.HandleFunc("GET /api/thumbnails/{version_id}/{size}", srv.handleThumbnail)

	// Health
	mux.HandleFunc("GET /health", srv.handleHealth)

	addr := os.Getenv("CATALOG_API_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	slog.Info("starting API server", "addr", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}

func openDB(path string) (*sql.DB, error) {
	dsn := path + "?_journal_mode=WAL&_foreign_keys=on"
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

// enabledEndpointIDs returns the IDs of all endpoints with enabled=true.
func (s *APIServer) enabledEndpointIDs() []string {
	var ids []string
	for _, ep := range s.cfg.Endpoints {
		if ep.Enabled {
			ids = append(ids, ep.ID)
		}
	}
	return ids
}

// ---------- Types ----------

type MovieListItem struct {
	ID             int64  `json:"id"`
	CanonicalTitle string `json:"canonical_title"`
	Year           int    `json:"year"`
	TMDBID         int    `json:"tmdb_id"`
	IMDBID         string `json:"imdb_id"`
	TotalVersions  int    `json:"total_versions"`
	Plot           string `json:"plot"`
}

type VersionInfo struct {
	ID                int64  `json:"id"`
	MovieID           int64  `json:"movie_id"`
	EndpointID        string `json:"endpoint_id"`
	DirectoryPath     string `json:"directory_path"`
	FilePath          string `json:"file_path"`
	RemoteURL         string `json:"remote_url"`
	Quality           string `json:"quality"`
	SubtitleLanguages string `json:"subtitle_languages"`
	CoverPath         string `json:"cover_path"`
	ThumbnailLowPath  string `json:"thumbnail_low_path"`
	ThumbnailHighPath string `json:"thumbnail_high_path"`
	FramePaths        string `json:"frame_paths"`
	Fingerprint       string `json:"fingerprint"`
}

type MovieDetail struct {
	ID             int64         `json:"id"`
	CanonicalTitle string        `json:"canonical_title"`
	Year           int           `json:"year"`
	TMDBID         int           `json:"tmdb_id"`
	IMDBID         string        `json:"imdb_id"`
	Plot           string        `json:"plot"`
	Language       string        `json:"language"`
	Actors         string        `json:"actors"`
	ScoreIMDB      float64       `json:"score_imdb"`
	ScoreRT        float64       `json:"score_rotten_tomatoes"`
	TotalVersions  int           `json:"total_versions"`
	Versions       []VersionInfo `json:"versions"`
}

// ---------- Handlers ----------

func (s *APIServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func (s *APIServer) handleListMovies(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))

	enabledEndpoints := s.enabledEndpointIDs()
	if len(enabledEndpoints) == 0 {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"movies": []MovieListItem{},
			"count":  0,
		})
		return
	}

	// Build placeholders for enabled endpoint IDs
	placeholders := make([]string, len(enabledEndpoints))
	args := make([]interface{}, len(enabledEndpoints))
	for i, epID := range enabledEndpoints {
		placeholders[i] = "?"
		args[i] = epID
	}
	placeholderStr := strings.Join(placeholders, ", ")

	// Only return movies that have at least one version on an enabled endpoint
	query := fmt.Sprintf(`
		SELECT DISTINCT m.id, m.canonical_title, m.year, m.tmdb_id, m.imdb_id, m.total_versions, m.plot
		 FROM movies m
		 JOIN movie_versions mv ON mv.movie_id = m.id
		 WHERE mv.endpoint_id IN (%s)
		 ORDER BY m.canonical_title LIMIT ? OFFSET ?`, placeholderStr)
	args = append(args, limit, offset)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var movies []MovieListItem
	for rows.Next() {
		var m MovieListItem
		if err := rows.Scan(&m.ID, &m.CanonicalTitle, &m.Year, &m.TMDBID, &m.IMDBID, &m.TotalVersions, &m.Plot); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		movies = append(movies, m)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"movies": movies,
		"count":  len(movies),
	})
}

func (s *APIServer) handleGetMovie(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid movie id", http.StatusBadRequest)
		return
	}

	var m MovieDetail
	err = s.db.QueryRow(
		`SELECT id, canonical_title, year, tmdb_id, imdb_id, plot, language, actors,
			score_imdb, score_rotten_tomatoes, total_versions
		 FROM movies WHERE id = ?`,
		id,
	).Scan(&m.ID, &m.CanonicalTitle, &m.Year, &m.TMDBID, &m.IMDBID, &m.Plot,
		&m.Language, &m.Actors, &m.ScoreIMDB, &m.ScoreRT, &m.TotalVersions,
	)
	if err == sql.ErrNoRows {
		http.Error(w, "movie not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	enabledEndpoints := s.enabledEndpointIDs()
	if len(enabledEndpoints) == 0 {
		http.Error(w, "no enabled endpoints", http.StatusServiceUnavailable)
		return
	}

	// Build placeholders for enabled endpoint IDs
	placeholders := make([]string, len(enabledEndpoints))
	args := make([]interface{}, len(enabledEndpoints)+1)
	args[0] = id
	for i, epID := range enabledEndpoints {
		placeholders[i] = "?"
		args[i+1] = epID
	}
	placeholderStr := strings.Join(placeholders, ", ")

	rows, err := s.db.Query(
		fmt.Sprintf(`
			SELECT id, movie_id, endpoint_id, directory_path, file_path, remote_url,
				quality, subtitle_languages, cover_path, thumbnail_low_path,
				thumbnail_high_path, frame_paths, fingerprint
			 FROM movie_versions WHERE movie_id = ? AND endpoint_id IN (%s)
			 ORDER BY file_path`, placeholderStr),
		args...,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	for rows.Next() {
		var v VersionInfo
		if err := rows.Scan(&v.ID, &v.MovieID, &v.EndpointID, &v.DirectoryPath,
			&v.FilePath, &v.RemoteURL, &v.Quality, &v.SubtitleLanguages,
			&v.CoverPath, &v.ThumbnailLowPath, &v.ThumbnailHighPath,
			&v.FramePaths, &v.Fingerprint,
		); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		m.Versions = append(m.Versions, v)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(m)
}

func (s *APIServer) handleGetVersion(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid version id", http.StatusBadRequest)
		return
	}

	var v VersionInfo
	err = s.db.QueryRow(
		`SELECT id, movie_id, endpoint_id, directory_path, file_path, remote_url,
			quality, subtitle_languages, cover_path, thumbnail_low_path,
			thumbnail_high_path, frame_paths, fingerprint
		 FROM movie_versions WHERE id = ?`,
		id,
	).Scan(&v.ID, &v.MovieID, &v.EndpointID, &v.DirectoryPath, &v.FilePath,
		&v.RemoteURL, &v.Quality, &v.SubtitleLanguages, &v.CoverPath,
		&v.ThumbnailLowPath, &v.ThumbnailHighPath, &v.FramePaths, &v.Fingerprint,
	)
	if err == sql.ErrNoRows {
		http.Error(w, "version not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *APIServer) handleSearchMovies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		http.Error(w, "missing query parameter q", http.StatusBadRequest)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 20
	}

	enabledEndpoints := s.enabledEndpointIDs()
	if len(enabledEndpoints) == 0 {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"query":  q,
			"movies": []MovieListItem{},
			"count":  0,
		})
		return
	}

	// Build placeholders for enabled endpoint IDs
	placeholders := make([]string, len(enabledEndpoints))
	args := make([]interface{}, len(enabledEndpoints)+3)
	args[0] = "%" + q + "%"
	args[1] = "%" + q + "%"
	args[2] = limit
	for i, epID := range enabledEndpoints {
		placeholders[i] = "?"
		args[i+3] = epID
	}
	placeholderStr := strings.Join(placeholders, ", ")

	rows, err := s.db.Query(
		fmt.Sprintf(`
			SELECT DISTINCT m.id, m.canonical_title, m.year, m.tmdb_id, m.imdb_id, m.total_versions, m.plot
			 FROM movies m
			 JOIN movie_versions mv ON mv.movie_id = m.id
			 WHERE (m.canonical_title LIKE ? OR m.plot LIKE ?)
			   AND mv.endpoint_id IN (%s)
			 ORDER BY m.canonical_title LIMIT ?`, placeholderStr),
		args...,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var movies []MovieListItem
	for rows.Next() {
		var m MovieListItem
		if err := rows.Scan(&m.ID, &m.CanonicalTitle, &m.Year, &m.TMDBID, &m.IMDBID, &m.TotalVersions, &m.Plot); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		movies = append(movies, m)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"query":  q,
		"movies": movies,
		"count":  len(movies),
	})
}

// ---------- Asset handlers ----------

func (s *APIServer) handleCover(w http.ResponseWriter, r *http.Request) {
	versionIDStr := r.PathValue("version_id")
	versionID, err := strconv.ParseInt(versionIDStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid version id", http.StatusBadRequest)
		return
	}

	var coverPath string
	err = s.db.QueryRow(
		`SELECT cover_path FROM movie_versions WHERE id = ? AND cover_path != ''`,
		versionID,
	).Scan(&coverPath)
	if err == sql.ErrNoRows {
		http.Error(w, "no cover for this version", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	size := r.URL.Query().Get("size")
	if size != "" && size != "original" {
		cacheKey := fmt.Sprintf("cover_%d_%s", versionID, size)
		if data, ok := s.cache[cacheKey]; ok {
			s.serveImage(w, data, "image/jpeg")
			return
		}
		resized, err := s.resizeCover(coverPath, size)
		if err != nil {
			slog.Warn("cover resize failed, serving original", "path", coverPath, "error", err)
			http.ServeFile(w, r, coverPath)
			return
		}
		s.cache[cacheKey] = resized
		s.serveImage(w, resized, "image/jpeg")
		return
	}

	http.ServeFile(w, r, coverPath)
}

func (s *APIServer) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	versionIDStr := r.PathValue("version_id")
	size := r.PathValue("size") // "low" or "high"

	versionID, err := strconv.ParseInt(versionIDStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid version id", http.StatusBadRequest)
		return
	}

	var thumbPath string
	switch size {
	case "low":
		err = s.db.QueryRow(
			`SELECT thumbnail_low_path FROM movie_versions WHERE id = ? AND thumbnail_low_path != ''`,
			versionID,
		).Scan(&thumbPath)
	case "high":
		err = s.db.QueryRow(
			`SELECT thumbnail_high_path FROM movie_versions WHERE id = ? AND thumbnail_high_path != ''`,
			versionID,
		).Scan(&thumbPath)
	default:
		http.Error(w, "invalid size (use 'low' or 'high')", http.StatusBadRequest)
		return
	}
	if err == sql.ErrNoRows {
		http.Error(w, "no thumbnail for this version", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	http.ServeFile(w, r, thumbPath)
}

// resizeCover uses ffmpeg to resize a cover image to a given width.
func (s *APIServer) resizeCover(coverPath, size string) ([]byte, error) {
	widthStr := strings.TrimPrefix(size, "w")
	width, err := strconv.Atoi(widthStr)
	if err != nil {
		return nil, fmt.Errorf("invalid size %q: %w", size, err)
	}

	cmd := exec.Command("ffmpeg",
		"-v", "error",
		"-i", coverPath,
		"-vf", fmt.Sprintf("scale=%d:-1", width),
		"-q:v", "85",
		"-f", "image2pipe",
		"-",
	)
	return cmd.Output()
}

func (s *APIServer) serveImage(w http.ResponseWriter, data []byte, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(data)
}
