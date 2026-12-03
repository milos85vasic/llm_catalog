package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"llm-catalog/internal/assets"
	"llm-catalog/internal/config"
)

// APIServer serves the movie catalogue over HTTP and resizes cover assets on demand.
type APIServer struct {
	db  *sql.DB
	cfg *config.Config
	ast *assets.Manager

	// cacheMu guards cache: handlers run on separate goroutines and Go maps
	// panic on concurrent writes, so every read and write needs the lock.
	cacheMu sync.RWMutex
	cache   map[string][]byte // simple in-memory cache for resized images
}

// newServer constructs the legacy API server around an already-open database.
// Kept separate from main so tests can build the real server without loading
// config.yaml from the working directory.
func newServer(database *sql.DB, cfg *config.Config) *APIServer {
	return &APIServer{
		db:    database,
		cfg:   cfg,
		ast:   assets.NewManager(cfg.Assets),
		cache: make(map[string][]byte),
	}
}

// newRouter builds the legacy server's route table. Extracted from main so tests
// exercise the real mux (including path-parameter parsing) rather than a copy of
// the registrations.
func newRouter(srv *APIServer) http.Handler {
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

	return mux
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

	srv := newServer(database, cfg)

	addr := os.Getenv("CATALOG_API_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	slog.Info("starting API server", "addr", addr)
	if err := http.ListenAndServe(addr, newRouter(srv)); err != nil {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}

func openDB(path string) (*sql.DB, error) {
	// busy_timeout matters here: this server only reads, but a catalogue scan may
	// be writing at the same time, and without it every concurrent read fails
	// with SQLITE_BUSY and surfaces as an HTTP 500.
	dsn := path + "?_journal_mode=WAL&_foreign_keys=on&_pragma=busy_timeout(10000)"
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

// inListClause returns the SQL fragment for an IN (...) list of n bind
// parameters. It is built only from "?" and ", " so nothing derived from config
// or a request can ever reach the query text — the values themselves are always
// bound as parameters.
func inListClause(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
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
		json.NewEncoder(w).Encode(map[string]any{
			"movies": []MovieListItem{},
			"count":  0,
		})
		return
	}

	// Build argument list for enabled endpoint IDs
	args := make([]any, len(enabledEndpoints))
	for i, epID := range enabledEndpoints {
		args[i] = epID
	}

	// Only return movies that have at least one version on an enabled endpoint.
	// Every nullable column is wrapped in COALESCE: the schema allows NULL in all
	// of them and database/sql cannot scan NULL into a string/int, which used to
	// surface as "converting NULL to string is unsupported" (HTTP 500) for any
	// row that had not been enriched yet.
	//
	// The IN list is built from inListClause, which emits only "?"; the endpoint
	// IDs themselves are bound as parameters below, never concatenated into SQL.
	query := `
		SELECT DISTINCT m.id, m.canonical_title, COALESCE(m.year, 0), COALESCE(m.tmdb_id, 0),
			COALESCE(m.imdb_id, ''), COALESCE(m.total_versions, 0), COALESCE(m.plot, '')
		 FROM movies m
		 JOIN movie_versions mv ON mv.movie_id = m.id
		 WHERE mv.endpoint_id IN (` + inListClause(len(enabledEndpoints)) + `)
		 ORDER BY m.canonical_title LIMIT ? OFFSET ?`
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
	// rows.Err() must be checked: a mid-iteration failure (busy DB, driver error)
	// otherwise returns a partial list with HTTP 200 and looks like real data.
	if err := rows.Err(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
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
		`SELECT id, canonical_title, COALESCE(year, 0), COALESCE(tmdb_id, 0),
			COALESCE(imdb_id, ''), COALESCE(plot, ''), COALESCE(language, ''),
			COALESCE(actors, ''), COALESCE(score_imdb, 0),
			COALESCE(score_rotten_tomatoes, 0), COALESCE(total_versions, 0)
		 FROM movies WHERE id = ?`,
		id,
	).Scan(&m.ID, &m.CanonicalTitle, &m.Year, &m.TMDBID, &m.IMDBID, &m.Plot,
		&m.Language, &m.Actors, &m.ScoreIMDB, &m.ScoreRT, &m.TotalVersions,
	)
	if errors.Is(err, sql.ErrNoRows) {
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

	// Build argument list for enabled endpoint IDs
	args := make([]any, len(enabledEndpoints)+1)
	args[0] = id
	for i, epID := range enabledEndpoints {
		args[i+1] = epID
	}
	placeholderStr := inListClause(len(enabledEndpoints))

	rows, err := s.db.Query(
		`
			SELECT id, movie_id, endpoint_id, directory_path, file_path, remote_url,
				COALESCE(quality, ''), COALESCE(subtitle_languages, ''), COALESCE(cover_path, ''),
				COALESCE(thumbnail_low_path, ''), COALESCE(thumbnail_high_path, ''),
				COALESCE(frame_paths, ''), COALESCE(fingerprint, '')
			 FROM movie_versions WHERE movie_id = ? AND endpoint_id IN (`+placeholderStr+`)
			 ORDER BY file_path`,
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
	if err := rows.Err(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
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
			COALESCE(quality, ''), COALESCE(subtitle_languages, ''), COALESCE(cover_path, ''),
			COALESCE(thumbnail_low_path, ''), COALESCE(thumbnail_high_path, ''),
			COALESCE(frame_paths, ''), COALESCE(fingerprint, '')
		 FROM movie_versions WHERE id = ?`,
		id,
	).Scan(&v.ID, &v.MovieID, &v.EndpointID, &v.DirectoryPath, &v.FilePath,
		&v.RemoteURL, &v.Quality, &v.SubtitleLanguages, &v.CoverPath,
		&v.ThumbnailLowPath, &v.ThumbnailHighPath, &v.FramePaths, &v.Fingerprint,
	)
	if errors.Is(err, sql.ErrNoRows) {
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
		json.NewEncoder(w).Encode(map[string]any{
			"query":  q,
			"movies": []MovieListItem{},
			"count":  0,
		})
		return
	}

	// Build the argument list for the enabled endpoint IDs.
	// Argument order must match placeholder order in the query below:
	// (title LIKE ?, plot LIKE ?), endpoint list, LIMIT. Placing limit before the
	// endpoint IDs shifted every binding by one, so LIMIT received the endpoint
	// string and the endpoint filter received an integer — searches either
	// errored or returned nothing.
	args := make([]any, 0, len(enabledEndpoints)+3)
	args = append(args, "%"+q+"%", "%"+q+"%")
	for _, epID := range enabledEndpoints {
		args = append(args, epID)
	}
	args = append(args, limit)
	placeholderStr := inListClause(len(enabledEndpoints))

	rows, err := s.db.Query(
		`
			SELECT DISTINCT m.id, m.canonical_title, COALESCE(m.year, 0), COALESCE(m.tmdb_id, 0),
				COALESCE(m.imdb_id, ''), COALESCE(m.total_versions, 0), COALESCE(m.plot, '')
			 FROM movies m
			 JOIN movie_versions mv ON mv.movie_id = m.id
			 WHERE (m.canonical_title LIKE ? OR m.plot LIKE ?)
			   AND mv.endpoint_id IN (`+placeholderStr+`)
			 ORDER BY m.canonical_title LIMIT ?`,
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
	if err := rows.Err(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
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
		// COALESCE first: `cover_path != ''` is NULL for a NULL column, so the row
		// is filtered out and the handler answers 404 instead of scanning NULL.
		`SELECT COALESCE(cover_path, '') FROM movie_versions WHERE id = ? AND COALESCE(cover_path, '') != ''`,
		versionID,
	).Scan(&coverPath)
	if errors.Is(err, sql.ErrNoRows) {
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
		s.cacheMu.RLock()
		cached, ok := s.cache[cacheKey]
		s.cacheMu.RUnlock()
		if ok {
			s.serveImage(w, cached, "image/jpeg")
			return
		}
		resized, err := s.resizeCover(coverPath, size)
		if err != nil {
			slog.Warn("cover resize failed, serving original", "path", coverPath, "error", err)
			http.ServeFile(w, r, coverPath)
			return
		}
		s.cacheMu.Lock()
		// Keep the resize cache bounded: it was an unbounded map, so every distinct
		// (version, size) pair a client asked for stayed resident forever.
		if len(s.cache) >= maxResizeCacheEntries {
			for k := range s.cache {
				delete(s.cache, k)
				break
			}
		}
		s.cache[cacheKey] = resized
		s.cacheMu.Unlock()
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
			`SELECT COALESCE(thumbnail_low_path, '') FROM movie_versions WHERE id = ? AND COALESCE(thumbnail_low_path, '') != ''`,
			versionID,
		).Scan(&thumbPath)
	case "high":
		err = s.db.QueryRow(
			`SELECT COALESCE(thumbnail_high_path, '') FROM movie_versions WHERE id = ? AND COALESCE(thumbnail_high_path, '') != ''`,
			versionID,
		).Scan(&thumbPath)
	default:
		http.Error(w, "invalid size (use 'low' or 'high')", http.StatusBadRequest)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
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
// maxCoverWidth caps a requested cover width. Without it, ?size=w100000 asked
// ffmpeg to upscale a poster to 100000px wide and buffered the result in memory,
// so a handful of requests could exhaust RAM.
const maxCoverWidth = 2000

// maxResizeCacheEntries bounds the in-memory resize cache.
const maxResizeCacheEntries = 256

func (s *APIServer) resizeCover(coverPath, size string) ([]byte, error) {
	widthStr := strings.TrimPrefix(size, "w")
	width, err := strconv.Atoi(widthStr)
	if err != nil {
		return nil, fmt.Errorf("invalid size %q: %w", size, err)
	}
	if width < 16 || width > maxCoverWidth {
		return nil, fmt.Errorf("invalid size %q: width must be between 16 and %d", size, maxCoverWidth)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffmpeg",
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
