package main

// HTTP-layer tests for the legacy net/http API server.
//
// Every test runs against a REAL SQLite database created in t.TempDir() via
// db.Open + db.Migrate and seeds rows through the REAL write path
// (db.UpsertMovieTx / db.InsertVersionTx / db.InsertVideoStreamTx /
// db.InsertAssetTx inside a transaction), so the tests cannot drift from how the
// catalog actually stores data. No mocks, no stubs, no network, no ffmpeg.
//
// Requests are issued through the real http.ServeMux built by newRouter, so Go's
// route matching and path-parameter parsing (/api/movies/{id},
// /api/thumbnails/{version_id}/{size}) are exercised instead of the handler
// methods being called directly.
//
// The headline regression is TestListMovies_NullableColumnsAreNull and its
// siblings: every metadata column in this schema is nullable, and scanning a
// NULL into a string/int/float64 makes database/sql fail with
// "converting NULL to string is unsupported", which the handlers used to surface
// as HTTP 500 for any movie that had not been enriched yet.

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
)

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

// newTestDB returns a migrated, empty catalogue database backed by a real file on
// disk (WAL mode needs a file, and t.TempDir() keeps each test isolated).
func newTestDB(t *testing.T) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "catalog.db")
	database, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil && err != sql.ErrConnDone {
			t.Errorf("close database: %v", err)
		}
	})

	if err := db.Migrate(database); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return database
}

// endpoints builds the config slice the server reads to decide which endpoint IDs
// are visible. enabled lists the IDs that should be enabled; everything else is
// registered but disabled, mirroring a config.yaml where a NAS is switched off.
func endpoints(enabled []string, disabled ...string) []config.Endpoint {
	eps := make([]config.Endpoint, 0, len(enabled)+len(disabled))
	for _, id := range enabled {
		eps = append(eps, config.Endpoint{ID: id, Name: id, Enabled: true})
	}
	for _, id := range disabled {
		eps = append(eps, config.Endpoint{ID: id, Name: id, Enabled: false})
	}
	return eps
}

// newTestRouter wires the production route table around a server backed by the
// test database. Passing the enabled endpoint IDs through config is the only
// input the handlers take from config.yaml.
func newTestRouter(t *testing.T, database *sql.DB, enabled []string, disabled ...string) http.Handler {
	t.Helper()

	cfg := &config.Config{Endpoints: endpoints(enabled, disabled...)}
	return newRouter(newServer(database, cfg))
}

func do(t *testing.T, router http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()

	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode JSON response %q: %v", rec.Body.String(), err)
	}
	return out
}

func requireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()

	if rec.Code != want {
		t.Fatalf("status: got %d want %d (body: %s)", rec.Code, want, rec.Body.String())
	}
}

// listResponse is the envelope returned by /api/movies and /api/search.
type listResponse struct {
	Query  string          `json:"query"`
	Movies []MovieListItem `json:"movies"`
	Count  int             `json:"count"`
}

// ---------------------------------------------------------------------------
// Seed helpers — all writes go through the real db write path
// ---------------------------------------------------------------------------

func seedMovie(t *testing.T, database *sql.DB, m db.MovieRow) int64 {
	t.Helper()

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("begin movie tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	id, err := db.UpsertMovieTx(tx, m)
	if err != nil {
		t.Fatalf("db.UpsertMovieTx(%q): %v", m.CanonicalTitle, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit movie tx: %v", err)
	}
	return id
}

func seedVersion(t *testing.T, database *sql.DB, v db.VersionRow) int64 {
	t.Helper()

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("begin version tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	id, err := db.InsertVersionTx(tx, v)
	if err != nil {
		t.Fatalf("db.InsertVersionTx(%q): %v", v.FilePath, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit version tx: %v", err)
	}
	return id
}

// seedMovieWithVersion inserts a movie plus one complete version, stream and
// asset inside a single transaction — the same grouped write the scanner performs
// — and returns the two ids.
func seedMovieWithVersion(t *testing.T, database *sql.DB, m db.MovieRow, v db.VersionRow) (int64, int64) {
	t.Helper()

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("begin grouped tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	movieID, err := db.UpsertMovieTx(tx, m)
	if err != nil {
		t.Fatalf("db.UpsertMovieTx(%q): %v", m.CanonicalTitle, err)
	}

	v.MovieID = movieID
	versionID, err := db.InsertVersionTx(tx, v)
	if err != nil {
		t.Fatalf("db.InsertVersionTx(%q): %v", v.FilePath, err)
	}

	if err := db.InsertVideoStreamTx(tx, db.VideoStreamRow{
		VersionID:   versionID,
		StreamIndex: 0,
		StreamType:  "video",
		CodecName:   "hevc",
		Width:       1920,
		Height:      1080,
	}); err != nil {
		t.Fatalf("db.InsertVideoStreamTx: %v", err)
	}

	if err := db.InsertAssetTx(tx, versionID, "cover", "/assets/covers/test.jpg", 1000, 1500, 4096, "deadbeef"); err != nil {
		t.Fatalf("db.InsertAssetTx: %v", err)
	}

	if err := tx.Commit(); err != nil {
		t.Fatalf("commit grouped tx: %v", err)
	}
	return movieID, versionID
}

// seedBareMovie inserts a movie row with ONLY the NOT NULL columns, leaving every
// nullable column at NULL. This is the shape of a row written by an older build
// before enrichment ran, and it is the exact input that used to produce
// "converting NULL to string is unsupported" -> HTTP 500.
//
// It cannot go through db.UpsertMovieTx because that helper binds Go zero values
// ("" and 0) rather than NULL, so the raw INSERT is the only way to reproduce a
// legacy NULL row faithfully.
func seedBareMovie(t *testing.T, database *sql.DB, title string) int64 {
	t.Helper()

	res, err := database.Exec(
		`INSERT INTO movies (canonical_title, created_at, updated_at) VALUES (?, '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')`,
		title,
	)
	if err != nil {
		t.Fatalf("insert bare movie %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("bare movie last insert id: %v", err)
	}
	return id
}

// seedBareVersion inserts a version row with only the NOT NULL columns populated,
// leaving every nullable column at NULL.
func seedBareVersion(t *testing.T, database *sql.DB, movieID int64, endpointID string) int64 {
	t.Helper()

	res, err := database.Exec(
		`INSERT INTO movie_versions (movie_id, endpoint_id, directory_path, file_path, remote_url, created_at, updated_at)
		 VALUES (?, ?, '/media/bare', '/media/bare/movie.mkv', 'smb://nas/media/bare/movie.mkv',
			'2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')`,
		movieID, endpointID,
	)
	if err != nil {
		t.Fatalf("insert bare version: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("bare version last insert id: %v", err)
	}
	return id
}

// ---------------------------------------------------------------------------
// NULL-scan regressions: the whole point of this test file
// ---------------------------------------------------------------------------

// TestListMovies_NullableColumnsAreNull pins the regression: a movie whose every
// nullable column is NULL must be listed with HTTP 200 and zero values, not 500.
func TestListMovies_NullableColumnsAreNull(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	movieID := seedBareMovie(t, database, "Unenriched Movie")
	seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/movies")
	requireStatus(t, rec, http.StatusOK)

	body := decode[listResponse](t, rec)
	if body.Count != 1 || len(body.Movies) != 1 {
		t.Fatalf("expected exactly 1 movie, got count=%d len=%d (body: %s)", body.Count, len(body.Movies), rec.Body.String())
	}

	got := body.Movies[0]
	if got.ID != movieID {
		t.Errorf("id: got %d want %d", got.ID, movieID)
	}
	if got.CanonicalTitle != "Unenriched Movie" {
		t.Errorf("canonical_title: got %q", got.CanonicalTitle)
	}
	// NULL columns must degrade to Go zero values, not to an error or a panic.
	if got.Year != 0 {
		t.Errorf("year: got %d want 0 for NULL", got.Year)
	}
	if got.TMDBID != 0 {
		t.Errorf("tmdb_id: got %d want 0 for NULL", got.TMDBID)
	}
	if got.IMDBID != "" {
		t.Errorf("imdb_id: got %q want \"\" for NULL", got.IMDBID)
	}
	if got.Plot != "" {
		t.Errorf("plot: got %q want \"\" for NULL", got.Plot)
	}
	if got.TotalVersions != 0 {
		t.Errorf("total_versions: got %d want 0 for NULL", got.TotalVersions)
	}
}

// TestGetMovie_AllNullableColumnsNull covers the detail endpoint, including the
// versions sub-query whose columns are nullable too.
func TestGetMovie_AllNullableColumnsNull(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	movieID := seedBareMovie(t, database, "Bare Detail")
	seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/movies/"+itoa(movieID))
	requireStatus(t, rec, http.StatusOK)

	detail := decode[MovieDetail](t, rec)
	if detail.ID != movieID {
		t.Errorf("id: got %d want %d", detail.ID, movieID)
	}
	if detail.Year != 0 || detail.TMDBID != 0 {
		t.Errorf("numeric nulls: year=%d tmdb_id=%d, want 0/0", detail.Year, detail.TMDBID)
	}
	if detail.IMDBID != "" || detail.Plot != "" || detail.Language != "" || detail.Actors != "" {
		t.Errorf("text nulls not zeroed: imdb_id=%q plot=%q language=%q actors=%q",
			detail.IMDBID, detail.Plot, detail.Language, detail.Actors)
	}
	if detail.ScoreIMDB != 0 || detail.ScoreRT != 0 {
		t.Errorf("score nulls: imdb=%v rt=%v, want 0/0", detail.ScoreIMDB, detail.ScoreRT)
	}
	if len(detail.Versions) != 1 {
		t.Fatalf("versions: got %d want 1 (body: %s)", len(detail.Versions), rec.Body.String())
	}

	v := detail.Versions[0]
	if v.EndpointID != "local" {
		t.Errorf("version endpoint_id: got %q", v.EndpointID)
	}
	if v.Quality != "" || v.CoverPath != "" || v.SubtitleLanguages != "" ||
		v.ThumbnailLowPath != "" || v.ThumbnailHighPath != "" || v.FramePaths != "" || v.Fingerprint != "" {
		t.Errorf("version text nulls not zeroed: %+v", v)
	}
}

// TestGetVersion_AllNullableColumnsNull covers the standalone version endpoint.
func TestGetVersion_AllNullableColumnsNull(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	movieID := seedBareMovie(t, database, "Bare Version")
	versionID := seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/versions/"+itoa(versionID))
	requireStatus(t, rec, http.StatusOK)

	version := decode[VersionInfo](t, rec)
	if version.ID != versionID || version.MovieID != movieID {
		t.Errorf("ids: got version=%d movie=%d want %d/%d", version.ID, version.MovieID, versionID, movieID)
	}
	if version.Quality != "" || version.CoverPath != "" || version.Fingerprint != "" {
		t.Errorf("nulls not zeroed: %+v", version)
	}
}

// TestSearchMovies_NullableColumnsAreNull proves search still finds a movie whose
// plot is NULL by matching the title, and does not 500 on the NULL plot column.
func TestSearchMovies_NullableColumnsAreNull(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	movieID := seedBareMovie(t, database, "Lighthouse Keeper")
	seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/search?q=Lighthouse")
	requireStatus(t, rec, http.StatusOK)

	body := decode[listResponse](t, rec)
	if body.Count != 1 {
		t.Fatalf("count: got %d want 1 (body: %s)", body.Count, rec.Body.String())
	}
	if body.Query != "Lighthouse" {
		t.Errorf("query echo: got %q", body.Query)
	}
	if body.Movies[0].Plot != "" {
		t.Errorf("plot: got %q want \"\" for NULL", body.Movies[0].Plot)
	}
}

// ---------------------------------------------------------------------------
// Populated rows
// ---------------------------------------------------------------------------

func TestGetMovie_FullyPopulated(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	movieID, versionID := seedMovieWithVersion(t, database,
		db.MovieRow{
			CanonicalTitle:      "The Matrix",
			Year:                1999,
			TMDBID:              603,
			IMDBID:              "tt0133093",
			Plot:                "A hacker learns the truth.",
			Language:            "en",
			Actors:              "Keanu Reeves, Carrie-Anne Moss",
			ScoreIMDB:           8.7,
			ScoreRottenTomatoes: 83,
			TotalVersions:       1,
			EnrichmentStatus:    "complete",
		},
		db.VersionRow{
			EndpointID:        "local",
			DirectoryPath:     "/media/The Matrix",
			FilePath:          "/media/The Matrix/movie.mkv",
			RemoteURL:         "smb://nas/media/The Matrix/movie.mkv",
			Quality:           "1080p",
			SubtitleLanguages: "en,de",
			CoverPath:         "/assets/covers/matrix.jpg",
			ThumbnailLowPath:  "/assets/thumbnails/matrix_low.jpg",
			ThumbnailHighPath: "/assets/thumbnails/matrix_high.jpg",
			FramePaths:        "/assets/frames/matrix",
			Fingerprint:       "sha256:abc",
		},
	)

	rec := do(t, router, http.MethodGet, "/api/movies/"+itoa(movieID))
	requireStatus(t, rec, http.StatusOK)

	detail := decode[MovieDetail](t, rec)
	if detail.CanonicalTitle != "The Matrix" || detail.Year != 1999 || detail.TMDBID != 603 {
		t.Errorf("identity fields wrong: %+v", detail)
	}
	if detail.IMDBID != "tt0133093" || detail.Language != "en" {
		t.Errorf("text fields wrong: imdb_id=%q language=%q", detail.IMDBID, detail.Language)
	}
	if detail.ScoreIMDB != 8.7 || detail.ScoreRT != 83 {
		t.Errorf("scores wrong: imdb=%v rt=%v", detail.ScoreIMDB, detail.ScoreRT)
	}
	if detail.TotalVersions != 1 {
		t.Errorf("total_versions: got %d want 1", detail.TotalVersions)
	}
	if len(detail.Versions) != 1 || detail.Versions[0].ID != versionID {
		t.Fatalf("versions: got %+v want single id %d", detail.Versions, versionID)
	}
	if detail.Versions[0].Quality != "1080p" || detail.Versions[0].CoverPath != "/assets/covers/matrix.jpg" {
		t.Errorf("version fields wrong: %+v", detail.Versions[0])
	}

	// The same version through its own endpoint.
	rec = do(t, router, http.MethodGet, "/api/versions/"+itoa(versionID))
	requireStatus(t, rec, http.StatusOK)
	version := decode[VersionInfo](t, rec)
	if version.Fingerprint != "sha256:abc" || version.SubtitleLanguages != "en,de" {
		t.Errorf("version detail wrong: %+v", version)
	}
}

// ---------------------------------------------------------------------------
// Pagination
// ---------------------------------------------------------------------------

func TestListMovies_PaginationAndOrdering(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	titles := []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo"}
	for _, title := range titles {
		seedMovieWithVersion(t, database,
			db.MovieRow{CanonicalTitle: title, TotalVersions: 1},
			db.VersionRow{
				EndpointID:    "local",
				DirectoryPath: "/media/" + title,
				FilePath:      "/media/" + title + "/movie.mkv",
				RemoteURL:     "smb://nas/media/" + title + "/movie.mkv",
			},
		)
	}

	cases := []struct {
		name      string
		target    string
		wantTitle []string
	}{
		{
			name:      "first page",
			target:    "/api/movies?limit=2&offset=0",
			wantTitle: []string{"Alpha", "Bravo"},
		},
		{
			name:      "second page",
			target:    "/api/movies?limit=2&offset=2",
			wantTitle: []string{"Charlie", "Delta"},
		},
		{
			name:      "tail page is short",
			target:    "/api/movies?limit=2&offset=4",
			wantTitle: []string{"Echo"},
		},
		{
			name:      "offset past the end",
			target:    "/api/movies?limit=2&offset=99",
			wantTitle: nil,
		},
		{
			// limit=abc fails Atoi and must fall back to the default of 50.
			name:      "unparseable limit falls back to default",
			target:    "/api/movies?limit=abc",
			wantTitle: titles,
		},
		{
			// A limit of 0 is also treated as "unset".
			name:      "zero limit falls back to default",
			target:    "/api/movies?limit=0",
			wantTitle: titles,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, router, http.MethodGet, tc.target)
			requireStatus(t, rec, http.StatusOK)

			body := decode[listResponse](t, rec)
			if body.Count != len(tc.wantTitle) || len(body.Movies) != len(tc.wantTitle) {
				t.Fatalf("count: got %d (len %d) want %d (body: %s)",
					body.Count, len(body.Movies), len(tc.wantTitle), rec.Body.String())
			}
			for i, want := range tc.wantTitle {
				if body.Movies[i].CanonicalTitle != want {
					t.Errorf("movie[%d]: got %q want %q", i, body.Movies[i].CanonicalTitle, want)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 404 / 400 behaviour
// ---------------------------------------------------------------------------

func TestMissingIDsReturn404(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	for _, target := range []string{
		"/api/movies/424242",
		"/api/versions/424242",
		"/api/covers/424242",
		"/api/thumbnails/424242/low",
		"/api/thumbnails/424242/high",
	} {
		t.Run(target, func(t *testing.T) {
			rec := do(t, router, http.MethodGet, target)
			// A missing row must be a clean 404 - never a 200 with an empty body
			// and never a 500 from scanning a NULL.
			requireStatus(t, rec, http.StatusNotFound)
		})
	}
}

func TestInvalidIDsReturn400(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	for _, target := range []string{
		"/api/movies/not-a-number",
		"/api/versions/not-a-number",
		"/api/covers/not-a-number",
		"/api/thumbnails/not-a-number/low",
	} {
		t.Run(target, func(t *testing.T) {
			rec := do(t, router, http.MethodGet, target)
			requireStatus(t, rec, http.StatusBadRequest)
		})
	}
}

func TestSearchRequiresQuery(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	rec := do(t, router, http.MethodGet, "/api/search")
	requireStatus(t, rec, http.StatusBadRequest)

	// An empty q is the same as a missing one.
	rec = do(t, router, http.MethodGet, "/api/search?q=")
	requireStatus(t, rec, http.StatusBadRequest)
}

// TestThumbnailRejectsUnknownSize covers the switch default branch.
func TestThumbnailRejectsUnknownSize(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	movieID := seedBareMovie(t, database, "Thumb Test")
	versionID := seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/thumbnails/"+itoa(versionID)+"/medium")
	requireStatus(t, rec, http.StatusBadRequest)
}

// TestCoverAndThumbnailNullPathsReturn404 proves the asset handlers filter NULL
// paths in SQL (a bare `col != ”` predicate is NULL for a NULL column and would
// otherwise leave the NULL to be scanned).
func TestCoverAndThumbnailNullPathsReturn404(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	movieID := seedBareMovie(t, database, "No Assets")
	versionID := seedBareVersion(t, database, movieID, "local")

	for _, target := range []string{
		"/api/covers/" + itoa(versionID),
		"/api/thumbnails/" + itoa(versionID) + "/low",
		"/api/thumbnails/" + itoa(versionID) + "/high",
	} {
		t.Run(target, func(t *testing.T) {
			rec := do(t, router, http.MethodGet, target)
			requireStatus(t, rec, http.StatusNotFound)
		})
	}
}

// ---------------------------------------------------------------------------
// Endpoint filtering — the SQL placeholder lists for enabled endpoint IDs
// ---------------------------------------------------------------------------

// TestListMovies_ZeroEnabledEndpoints proves the zero case never reaches SQL with
// an empty IN () list (which would be a syntax error -> 500). Seeded data must be
// hidden, not fatal.
func TestListMovies_ZeroEnabledEndpoints(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, nil, "local")

	movieID := seedBareMovie(t, database, "Hidden Movie")
	seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/movies")
	requireStatus(t, rec, http.StatusOK)

	body := decode[listResponse](t, rec)
	if body.Count != 0 || len(body.Movies) != 0 {
		t.Fatalf("disabled endpoints must hide movies: count=%d (body: %s)", body.Count, rec.Body.String())
	}
	// This branch emits an explicit empty array rather than null.
	if !contains(rec.Body.String(), `"movies":[]`) {
		t.Errorf("expected an empty JSON array for movies, got %s", rec.Body.String())
	}
}

func TestSearchMovies_ZeroEnabledEndpoints(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, nil, "local")

	movieID := seedBareMovie(t, database, "Hidden Movie")
	seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/search?q=Hidden")
	requireStatus(t, rec, http.StatusOK)

	body := decode[listResponse](t, rec)
	if body.Count != 0 {
		t.Fatalf("disabled endpoints must hide search results: count=%d (body: %s)", body.Count, rec.Body.String())
	}
}

// TestGetMovie_ZeroEnabledEndpoints pins the documented 503 for the detail
// endpoint when nothing is enabled (it cannot build a version filter at all).
func TestGetMovie_ZeroEnabledEndpoints(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, nil, "local")

	movieID := seedBareMovie(t, database, "Hidden Movie")
	seedBareVersion(t, database, movieID, "local")

	rec := do(t, router, http.MethodGet, "/api/movies/"+itoa(movieID))
	requireStatus(t, rec, http.StatusServiceUnavailable)
}

// TestListMovies_SingleEnabledEndpoint proves the one-element placeholder list
// filters correctly and still binds LIMIT/OFFSET in the right positions.
func TestListMovies_SingleEnabledEndpoint(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"}, "remote")

	localMovie := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Local Movie", TotalVersions: 1})
	seedVersion(t, database, db.VersionRow{
		MovieID:       localMovie,
		EndpointID:    "local",
		DirectoryPath: "/media/local",
		FilePath:      "/media/local/movie.mkv",
		RemoteURL:     "smb://nas/media/local/movie.mkv",
	})

	remoteMovie := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Remote Movie", TotalVersions: 1})
	seedVersion(t, database, db.VersionRow{
		MovieID:       remoteMovie,
		EndpointID:    "remote",
		DirectoryPath: "/media/remote",
		FilePath:      "/media/remote/movie.mkv",
		RemoteURL:     "smb://nas/media/remote/movie.mkv",
	})

	rec := do(t, router, http.MethodGet, "/api/movies")
	requireStatus(t, rec, http.StatusOK)

	body := decode[listResponse](t, rec)
	if body.Count != 1 || body.Movies[0].CanonicalTitle != "Local Movie" {
		t.Fatalf("expected only the enabled endpoint's movie, got %+v", body.Movies)
	}
}

// TestListMovies_MultipleEnabledEndpointsAndDistinct covers a multi-element
// placeholder list plus the DISTINCT that stops a movie with versions on two
// enabled endpoints from being listed twice.
func TestListMovies_MultipleEnabledEndpointsAndDistinct(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local", "remote"}, "offline")

	shared := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Shared Movie", TotalVersions: 2})
	for _, endpointID := range []string{"local", "remote"} {
		seedVersion(t, database, db.VersionRow{
			MovieID:       shared,
			EndpointID:    endpointID,
			DirectoryPath: "/media/shared-" + endpointID,
			FilePath:      "/media/shared-" + endpointID + "/movie.mkv",
			RemoteURL:     "smb://nas/media/shared-" + endpointID + "/movie.mkv",
		})
	}

	offline := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Offline Only", TotalVersions: 1})
	seedVersion(t, database, db.VersionRow{
		MovieID:       offline,
		EndpointID:    "offline",
		DirectoryPath: "/media/offline",
		FilePath:      "/media/offline/movie.mkv",
		RemoteURL:     "smb://nas/media/offline/movie.mkv",
	})

	rec := do(t, router, http.MethodGet, "/api/movies")
	requireStatus(t, rec, http.StatusOK)

	body := decode[listResponse](t, rec)
	if body.Count != 1 {
		t.Fatalf("DISTINCT failed: got %d rows (body: %s)", body.Count, rec.Body.String())
	}
	if body.Movies[0].CanonicalTitle != "Shared Movie" {
		t.Errorf("expected Shared Movie, got %q", body.Movies[0].CanonicalTitle)
	}

	// The detail endpoint filters its version list the same way.
	rec = do(t, router, http.MethodGet, "/api/movies/"+itoa(shared))
	requireStatus(t, rec, http.StatusOK)
	detail := decode[MovieDetail](t, rec)
	if len(detail.Versions) != 2 {
		t.Fatalf("detail versions: got %d want 2 for two enabled endpoints", len(detail.Versions))
	}
}

// TestGetMovie_DetailFiltersDisabledEndpointVersions proves a version living on a
// disabled endpoint is dropped from the detail version list.
func TestGetMovie_DetailFiltersDisabledEndpointVersions(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"}, "remote")

	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Half Hidden", TotalVersions: 2})
	for _, endpointID := range []string{"local", "remote"} {
		seedVersion(t, database, db.VersionRow{
			MovieID:       movieID,
			EndpointID:    endpointID,
			DirectoryPath: "/media/half-" + endpointID,
			FilePath:      "/media/half-" + endpointID + "/movie.mkv",
			RemoteURL:     "smb://nas/media/half-" + endpointID + "/movie.mkv",
		})
	}

	rec := do(t, router, http.MethodGet, "/api/movies/"+itoa(movieID))
	requireStatus(t, rec, http.StatusOK)

	detail := decode[MovieDetail](t, rec)
	if len(detail.Versions) != 1 {
		t.Fatalf("versions: got %d want 1 (body: %s)", len(detail.Versions), rec.Body.String())
	}
	if detail.Versions[0].EndpointID != "local" {
		t.Errorf("kept version from %q, want local", detail.Versions[0].EndpointID)
	}
}

// ---------------------------------------------------------------------------
// Search correctness
// ---------------------------------------------------------------------------

// TestSearchMovies_FindsMatchesByTitleAndPlot guards the bind-argument order.
//
// The handler used to append `limit` before the endpoint IDs while the SQL placed
// LIMIT last, shifting every parameter by one: the endpoint filter received an
// integer and LIMIT received an endpoint string, so searches silently returned
// zero rows. This test fails on that version because matches must be found.
func TestSearchMovies_FindsMatchesByTitleAndPlot(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	seedMovieWithVersion(t, database,
		db.MovieRow{CanonicalTitle: "The Lighthouse", Plot: "Two keepers lose their minds.", TotalVersions: 1},
		db.VersionRow{EndpointID: "local", DirectoryPath: "/media/lh", FilePath: "/media/lh/a.mkv", RemoteURL: "smb://nas/a.mkv"},
	)
	seedMovieWithVersion(t, database,
		db.MovieRow{CanonicalTitle: "Unrelated Feature", Plot: "A lighthouse appears in act three.", TotalVersions: 1},
		db.VersionRow{EndpointID: "local", DirectoryPath: "/media/uf", FilePath: "/media/uf/b.mkv", RemoteURL: "smb://nas/b.mkv"},
	)
	seedMovieWithVersion(t, database,
		db.MovieRow{CanonicalTitle: "Space Opera", Plot: "Nothing relevant here.", TotalVersions: 1},
		db.VersionRow{EndpointID: "local", DirectoryPath: "/media/so", FilePath: "/media/so/c.mkv", RemoteURL: "smb://nas/c.mkv"},
	)

	rec := do(t, router, http.MethodGet, "/api/search?q=lighthouse")
	requireStatus(t, rec, http.StatusOK)

	body := decode[listResponse](t, rec)
	if body.Count != 2 {
		t.Fatalf("count: got %d want 2 (title + plot match) (body: %s)", body.Count, rec.Body.String())
	}

	// LIMIT must actually limit: the same query with limit=1 returns one row.
	rec = do(t, router, http.MethodGet, "/api/search?q=lighthouse&limit=1")
	requireStatus(t, rec, http.StatusOK)
	body = decode[listResponse](t, rec)
	if body.Count != 1 {
		t.Fatalf("count with limit=1: got %d want 1 (body: %s)", body.Count, rec.Body.String())
	}
}

// ---------------------------------------------------------------------------
// Driver failure must not look like success
// ---------------------------------------------------------------------------

// TestQueryErrorsAreNotSilentPartialData forces the database to be closed before
// the request so every query fails at the driver level, then asserts each read
// endpoint answers 500 and never a 200 carrying a data envelope.
//
// Note on rows.Err(): modernc's SQLite driver reports failures at Query() time in
// every scenario reachable from a test binary (closed DB, missing table, locked
// file), so a mid-iteration error cannot be induced deterministically without a
// mock driver. The handlers check rows.Err() before writing any response — this
// test pins the observable contract: a failure produces 500 and no partial list.
func TestQueryErrorsAreNotSilentPartialData(t *testing.T) {
	database := newTestDB(t)

	// Seed while the connection is still healthy.
	movieID := seedBareMovie(t, database, "Doomed Movie")
	versionID := seedBareVersion(t, database, movieID, "local")

	router := newTestRouter(t, database, []string{"local"})

	if err := database.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	for _, target := range []string{
		"/api/movies",
		"/api/search?q=Doomed",
		"/api/movies/" + itoa(movieID),
		"/api/versions/" + itoa(versionID),
	} {
		t.Run(target, func(t *testing.T) {
			rec := do(t, router, http.MethodGet, target)
			requireStatus(t, rec, http.StatusInternalServerError)

			if contains(rec.Body.String(), `"movies"`) || contains(rec.Body.String(), `"canonical_title"`) {
				t.Errorf("error response leaked a data envelope: %s", rec.Body.String())
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Route table and health
// ---------------------------------------------------------------------------

// TestRouteTable pins the legacy route table so a rewiring mistake is caught here
// rather than by a client.
func TestRouteTable(t *testing.T) {
	database := newTestDB(t)
	router := newTestRouter(t, database, []string{"local"})

	t.Run("health", func(t *testing.T) {
		rec := do(t, router, http.MethodGet, "/health")
		requireStatus(t, rec, http.StatusOK)
		if got := decode[map[string]string](t, rec); got["status"] != "ok" {
			t.Errorf("health body: %+v", got)
		}
	})

	t.Run("unknown route is 404", func(t *testing.T) {
		rec := do(t, router, http.MethodGet, "/api/nope")
		requireStatus(t, rec, http.StatusNotFound)
	})

	t.Run("wrong method is 405", func(t *testing.T) {
		// Go 1.22+ ServeMux answers 405 when the path matches but the method does not.
		rec := do(t, router, http.MethodPost, "/api/movies")
		requireStatus(t, rec, http.StatusMethodNotAllowed)
	})
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

// contains reports whether substr appears in s (a tiny wrapper so the assertions
// above read as prose).
func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}
