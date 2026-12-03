package v1_test

// HTTP-layer tests for the v1 API handlers.
//
// Every test runs against a REAL SQLite database created in t.TempDir() via
// db.Open + db.Migrate and seeds rows through the REAL write path
// (db.UpsertMovieTx / db.InsertVersionTx / db.InsertVideoStreamTx /
// db.InsertAssetTx inside a transaction), so the tests cannot drift from how
// the catalog actually stores data. No mocks, no stubs, no network, no ffmpeg.
//
// Requests are issued through a real gin.Engine, so gin's route matching and
// path-parameter parsing (/movies/:id, /covers/:movie_id, /artwork/:movie_id/:type)
// are exercised rather than the handler closures being called directly.

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	v1 "llm-catalog/internal/api/v1"
	"llm-catalog/internal/db"
)

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

// newTestDB returns a migrated, empty catalogue database backed by a real file
// on disk (WAL mode needs a file, and t.TempDir() keeps each test isolated).
func newTestDB(t *testing.T) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "catalog.db")
	database, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	if err := db.Migrate(database); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return database
}

// newTestRouter mirrors the route table registered in cmd/api-gin/main.go.
// TestRouterMatchesMainWiring fails if these registrations drift from main.go.
// testAssetsRoot is the directory the cover/artwork handlers validate against.
// It is created once for the package and removed when the tests finish, so the
// handlers get a real root without every helper needing a *testing.T.
var testAssetsRoot string

// uniqueAssetsSubdir returns a fresh directory inside testAssetsRoot, so tests
// that need a servable asset stay within the root the handlers enforce.
func uniqueAssetsSubdir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(testAssetsRoot, "case-")
	if err != nil {
		t.Fatalf("create assets subdir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "catalog-test-assets-")
	if err != nil {
		panic("create test assets root: " + err.Error())
	}
	testAssetsRoot = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func newTestRouter(database *sql.DB) *gin.Engine {
	gin.SetMode(gin.TestMode)

	router := gin.New()
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	v1group := router.Group("/api/v1")
	{
		v1group.GET("/movies", v1.HandleListMovies(database))
		v1group.GET("/movies/:id", v1.HandleGetMovie(database))
		v1group.GET("/movies/:id/versions", v1.HandleGetMovieVersions(database))
		v1group.GET("/versions/:id", v1.HandleGetVersion(database))
		v1group.GET("/versions/:id/streams", v1.HandleGetVersionStreams(database))
		v1group.GET("/search", v1.HandleSearchMovies(database))
		v1group.GET("/stats", v1.HandleStats(database))
		v1group.GET("/provider-states", v1.HandleProviderStates(database))
		v1group.GET("/covers/:movie_id", v1.HandleCover(database, testAssetsRoot))
		v1group.GET("/artwork/:movie_id/:type", v1.HandleArtwork(database, testAssetsRoot))
		v1group.POST("/movies/:id/reprocess", v1.HandleReprocessMovie(database))
	}
	return router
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

func seedStream(t *testing.T, database *sql.DB, s db.VideoStreamRow) {
	t.Helper()

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("begin stream tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := db.InsertVideoStreamTx(tx, s); err != nil {
		t.Fatalf("db.InsertVideoStreamTx(index %d): %v", s.StreamIndex, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit stream tx: %v", err)
	}
}

func seedAsset(t *testing.T, database *sql.DB, versionID int64, typ, path string) {
	t.Helper()

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("begin asset tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := db.InsertAssetTx(tx, versionID, typ, path, 1920, 1080, 4096, ""); err != nil {
		t.Fatalf("db.InsertAssetTx(%q): %v", typ, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit asset tx: %v", err)
	}
}

// seedMovieWithVersion inserts one movie plus one complete version and returns both ids.
func seedMovieWithVersion(t *testing.T, database *sql.DB, title string) (int64, int64) {
	t.Helper()

	movieID := seedMovie(t, database, db.MovieRow{
		CanonicalTitle:   title,
		Year:             1999,
		Plot:             "A plot about " + title,
		EnrichmentStatus: "complete",
		TotalVersions:    1,
	})
	versionID := seedVersion(t, database, db.VersionRow{
		MovieID:          movieID,
		EndpointID:       "local",
		DirectoryPath:    "/media/" + title,
		FilePath:         "/media/" + title + "/movie.mkv",
		RemoteURL:        "smb://nas/media/" + title + "/movie.mkv",
		Quality:          "1080p",
		QualityLabel:     "BluRay",
		QualityScore:     90,
		ProcessingStatus: "complete",
	})
	return movieID, versionID
}

// ---------------------------------------------------------------------------
// Route wiring
// ---------------------------------------------------------------------------

// TestRouterMatchesMainWiring guards against the mirrored test route table
// drifting from the production route table in cmd/api-gin/main.go.
func TestRouterMatchesMainWiring(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "cmd", "api-gin", "main.go"))
	if err != nil {
		t.Fatalf("read cmd/api-gin/main.go: %v", err)
	}
	source := string(src)

	want := []string{
		`GET("/movies", v1.HandleListMovies(database))`,
		`GET("/movies/:id", v1.HandleGetMovie(database))`,
		`GET("/movies/:id/versions", v1.HandleGetMovieVersions(database))`,
		`GET("/versions/:id", v1.HandleGetVersion(database))`,
		`GET("/versions/:id/streams", v1.HandleGetVersionStreams(database))`,
		`GET("/search", v1.HandleSearchMovies(database))`,
		`GET("/stats", v1.HandleStats(database))`,
		`GET("/provider-states", v1.HandleProviderStates(database))`,
		`GET("/covers/:movie_id", v1.HandleCover(database, cfg.Assets.Root))`,
		`GET("/artwork/:movie_id/:type", v1.HandleArtwork(database, cfg.Assets.Root))`,
		`POST("/movies/:id/reprocess", v1.HandleReprocessMovie(database))`,
	}
	for _, registration := range want {
		if !strings.Contains(source, registration) {
			t.Errorf("cmd/api-gin/main.go no longer registers %s — test route table is out of date", registration)
		}
	}
}

func TestHealthEndpoint(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/health")
	requireStatus(t, rec, http.StatusOK)

	body := decode[map[string]string](t, rec)
	if body["status"] != "ok" {
		t.Fatalf("health status: got %q want %q", body["status"], "ok")
	}
}

// ---------------------------------------------------------------------------
// GET /api/v1/movies
// ---------------------------------------------------------------------------

type listResponse struct {
	Movies []v1.MovieListItem `json:"movies"`
	Count  int                `json:"count"`
	Limit  int                `json:"limit"`
	Offset int                `json:"offset"`
}

func TestListMovies_EmptyDB(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/movies")
	requireStatus(t, rec, http.StatusOK)

	got := decode[listResponse](t, rec)
	if got.Count != 0 {
		t.Errorf("count: got %d want 0", got.Count)
	}
	if len(got.Movies) != 0 {
		t.Errorf("movies: got %d entries want 0", len(got.Movies))
	}
	if got.Limit != 50 {
		t.Errorf("default limit: got %d want 50", got.Limit)
	}
	if got.Offset != 0 {
		t.Errorf("default offset: got %d want 0", got.Offset)
	}
}

func TestListMovies_OneRow(t *testing.T) {
	database := newTestDB(t)
	seedMovie(t, database, db.MovieRow{
		CanonicalTitle:      "The Matrix",
		OriginalTitle:       "The Matrix",
		Year:                1999,
		TMDBID:              603,
		IMDBID:              "tt0133093",
		Plot:                "A hacker learns the truth.",
		PosterPath:          "/poster.jpg",
		BackdropPath:        "/backdrop.jpg",
		ScoreIMDB:           8.7,
		ScoreRottenTomatoes: 83,
		ScoreMetacritic:     73,
		EnrichmentStatus:    "complete",
		TotalVersions:       2,
	})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies")
	requireStatus(t, rec, http.StatusOK)

	got := decode[listResponse](t, rec)
	if got.Count != 1 {
		t.Fatalf("count: got %d want 1", got.Count)
	}

	m := got.Movies[0]
	if m.CanonicalTitle != "The Matrix" {
		t.Errorf("canonical_title: got %q", m.CanonicalTitle)
	}
	if m.Year != 1999 {
		t.Errorf("year: got %d want 1999", m.Year)
	}
	if m.TMDBID != 603 {
		t.Errorf("tmdb_id: got %d want 603", m.TMDBID)
	}
	if m.IMDBID != "tt0133093" {
		t.Errorf("imdb_id: got %q", m.IMDBID)
	}
	if m.TotalVersions != 2 {
		t.Errorf("total_versions: got %d want 2", m.TotalVersions)
	}
	if m.ScoreIMDB != 8.7 {
		t.Errorf("score_imdb: got %v want 8.7", m.ScoreIMDB)
	}
	if m.ScoreRottenTomatoes != 83 || m.ScoreMetacritic != 73 {
		t.Errorf("rt/metacritic: got %d/%d want 83/73", m.ScoreRottenTomatoes, m.ScoreMetacritic)
	}
	if m.PosterPath != "/poster.jpg" || m.BackdropPath != "/backdrop.jpg" {
		t.Errorf("poster/backdrop: got %q/%q", m.PosterPath, m.BackdropPath)
	}
	if m.EnrichmentStatus != "complete" {
		t.Errorf("enrichment_status: got %q want complete", m.EnrichmentStatus)
	}
	if m.ID == 0 {
		t.Error("id: got 0, want a real row id")
	}
}

// seedFiveMovies inserts Movie A .. Movie E so ORDER BY canonical_title is testable.
func seedFiveMovies(t *testing.T, database *sql.DB) {
	t.Helper()

	for _, title := range []string{"Movie A", "Movie B", "Movie C", "Movie D", "Movie E"} {
		seedMovie(t, database, db.MovieRow{CanonicalTitle: title, Year: 2000})
	}
}

func TestListMovies_Pagination(t *testing.T) {
	database := newTestDB(t)
	seedFiveMovies(t, database)
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies?limit=2&offset=1")
	requireStatus(t, rec, http.StatusOK)

	got := decode[listResponse](t, rec)
	if got.Limit != 2 || got.Offset != 1 {
		t.Fatalf("echoed limit/offset: got %d/%d want 2/1", got.Limit, got.Offset)
	}
	if got.Count != 2 || len(got.Movies) != 2 {
		t.Fatalf("count: got %d want 2", got.Count)
	}
	if got.Movies[0].CanonicalTitle != "Movie B" || got.Movies[1].CanonicalTitle != "Movie C" {
		t.Fatalf("page contents: got [%q %q] want [Movie B Movie C]",
			got.Movies[0].CanonicalTitle, got.Movies[1].CanonicalTitle)
	}

	// Offset past the end must yield an empty page, not an error.
	rec = do(t, router, http.MethodGet, "/api/v1/movies?limit=10&offset=99")
	requireStatus(t, rec, http.StatusOK)
	got = decode[listResponse](t, rec)
	if got.Count != 0 {
		t.Fatalf("count past end: got %d want 0", got.Count)
	}
}

func TestListMovies_NonPositiveLimitAndNegativeOffsetFallBack(t *testing.T) {
	database := newTestDB(t)
	seedFiveMovies(t, database)
	router := newTestRouter(database)

	cases := []struct {
		name  string
		query string
	}{
		{"negative limit", "?limit=-5"},
		{"zero limit", "?limit=0"},
		{"garbage limit", "?limit=abc"},
		{"negative offset", "?offset=-3"},
		{"garbage offset", "?offset=xyz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, router, http.MethodGet, "/api/v1/movies"+tc.query)
			requireStatus(t, rec, http.StatusOK)

			got := decode[listResponse](t, rec)
			if got.Limit != 50 {
				t.Errorf("limit: got %d want fallback 50", got.Limit)
			}
			if got.Offset != 0 {
				t.Errorf("offset: got %d want fallback 0", got.Offset)
			}
			if got.Count != 5 {
				t.Errorf("count: got %d want 5 (all rows on first default page)", got.Count)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// GET /api/v1/movies/:id
// ---------------------------------------------------------------------------

func TestGetMovie_Found(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{
		CanonicalTitle:    "Blade Runner 2049",
		OriginalTitle:     "Blade Runner 2049",
		Year:              2017,
		TMDBID:            335984,
		IMDBID:            "tt1856101",
		Plot:              "A young blade runner unearths a secret.",
		Tagline:           "There is an order to things.",
		Language:          "en",
		Genres:            `["Science Fiction","Drama"]`,
		Keywords:          `["replicant","dystopia"]`,
		Cast:              `[{"name":"Ryan Gosling","character":"K","order":0,"profile_path":"/rg.jpg"}]`,
		Crew:              `[{"name":"Denis Villeneuve","department":"Directing","job":"Director","profile_path":"/dv.jpg"}]`,
		Actors:            "Ryan Gosling, Harrison Ford",
		ScoreIMDB:         8.0,
		ScoreTMDb:         7.5,
		Runtime:           164,
		Certification:     "R",
		PosterPath:        "/br2049.jpg",
		ReleaseDates:      `{"US":"2017-10-06"}`,
		EnrichmentStatus:  "complete",
		EnrichmentVersion: 3,
		EnrichmentSources: `["tmdb","omdb"]`,
		TotalVersions:     1,
	})
	seedVersion(t, database, db.VersionRow{
		MovieID:          movieID,
		EndpointID:       "nas",
		DirectoryPath:    "/media/br2049",
		FilePath:         "/media/br2049/br2049.mkv",
		RemoteURL:        "smb://nas/media/br2049/br2049.mkv",
		Quality:          "2160p",
		QualityScore:     100,
		ProcessingStatus: "complete",
	})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies/"+itoa(movieID))
	requireStatus(t, rec, http.StatusOK)

	got := decode[v1.MovieDetail](t, rec)
	if got.ID != movieID {
		t.Errorf("id: got %d want %d", got.ID, movieID)
	}
	if got.CanonicalTitle != "Blade Runner 2049" {
		t.Errorf("canonical_title: got %q", got.CanonicalTitle)
	}
	if got.Tagline != "There is an order to things." {
		t.Errorf("tagline: got %q", got.Tagline)
	}
	if got.Runtime != 164 || got.Certification != "R" {
		t.Errorf("runtime/certification: got %d/%q", got.Runtime, got.Certification)
	}
	if got.ScoreTMDb != 7.5 {
		t.Errorf("score_tmdb: got %v want 7.5", got.ScoreTMDb)
	}
	if got.ReleaseDate != `{"US":"2017-10-06"}` {
		t.Errorf("release_date: got %q (scanned verbatim from release_dates)", got.ReleaseDate)
	}
	if got.EnrichmentVersion != 3 {
		t.Errorf("enrichment_version: got %d want 3", got.EnrichmentVersion)
	}

	// JSON-encoded TEXT columns must be decoded into real JSON arrays/objects.
	if len(got.Genres) != 2 || got.Genres[0] != "Science Fiction" || got.Genres[1] != "Drama" {
		t.Errorf("genres: got %#v", got.Genres)
	}
	if len(got.Keywords) != 2 || got.Keywords[0] != "replicant" {
		t.Errorf("keywords: got %#v", got.Keywords)
	}
	if len(got.Cast) != 1 || got.Cast[0].Name != "Ryan Gosling" || got.Cast[0].Character != "K" {
		t.Errorf("cast: got %#v", got.Cast)
	}
	if len(got.Crew) != 1 || got.Crew[0].Job != "Director" {
		t.Errorf("crew: got %#v", got.Crew)
	}
	if len(got.EnrichmentSources) != 2 || got.EnrichmentSources[1] != "omdb" {
		t.Errorf("enrichment_sources: got %#v", got.EnrichmentSources)
	}

	// Detail responses embed the movie's versions.
	if len(got.Versions) != 1 {
		t.Fatalf("versions: got %d want 1", len(got.Versions))
	}
	if got.Versions[0].Quality != "2160p" || got.Versions[0].MovieID != movieID {
		t.Errorf("embedded version: got %#v", got.Versions[0])
	}
}

func TestGetMovie_NotFound(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/movies/424242")
	requireStatus(t, rec, http.StatusNotFound)

	body := decode[map[string]string](t, rec)
	if body["error"] != "movie not found" {
		t.Fatalf("error: got %q want %q", body["error"], "movie not found")
	}
}

func TestGetMovie_InvalidID(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/movies/not-a-number")
	requireStatus(t, rec, http.StatusBadRequest)

	body := decode[map[string]string](t, rec)
	if body["error"] != "invalid movie id" {
		t.Fatalf("error: got %q want %q", body["error"], "invalid movie id")
	}
}

func TestGetMovie_NoVersions(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Versionless", Year: 2020})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies/"+itoa(movieID))
	requireStatus(t, rec, http.StatusOK)

	got := decode[v1.MovieDetail](t, rec)
	if len(got.Versions) != 0 {
		t.Fatalf("versions: got %d want 0", len(got.Versions))
	}
}

// TestGetMovie_NullColumns covers a movie row whose optional metadata columns are
// NULL — the schema declares them nullable and rows written outside
// UpsertMovieTx (or by older versions of it) really can be NULL. The handler
// must degrade to zero values instead of failing the request.
func TestGetMovie_NullColumns(t *testing.T) {
	database := newTestDB(t)
	ts := time.Now().UTC().Format("2006-01-02T15:04:05Z")

	// Only the NOT NULL columns are supplied; everything else stays NULL.
	res, err := database.Exec(
		`INSERT INTO movies (canonical_title, created_at, updated_at) VALUES (?, ?, ?)`,
		"Null Heavy", ts, ts,
	)
	if err != nil {
		t.Fatalf("insert movie with NULL columns: %v", err)
	}
	movieID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id: %v", err)
	}
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies/"+itoa(movieID))
	requireStatus(t, rec, http.StatusOK)

	got := decode[v1.MovieDetail](t, rec)
	if got.CanonicalTitle != "Null Heavy" {
		t.Errorf("canonical_title: got %q", got.CanonicalTitle)
	}
	if got.Year != 0 || got.Runtime != 0 || got.TMDBID != 0 {
		t.Errorf("NULL integers must decode as 0, got year=%d runtime=%d tmdb=%d",
			got.Year, got.Runtime, got.TMDBID)
	}
	if got.Plot != "" || got.PosterPath != "" {
		t.Errorf("NULL text must decode as empty, got plot=%q poster=%q",
			got.Plot, got.PosterPath)
	}
	// enrichment_status carries a schema DEFAULT 'pending', so it is not NULL here.
	if got.EnrichmentStatus != "pending" {
		t.Errorf("enrichment_status: got %q want schema default pending", got.EnrichmentStatus)
	}
	if len(got.Genres) != 0 || len(got.Cast) != 0 {
		t.Errorf("NULL JSON columns must decode as empty, got genres=%#v cast=%#v", got.Genres, got.Cast)
	}
}

// TestListMovies_NullColumns covers the same NULL durability on the list endpoint:
// a single row with NULL numeric metadata must not take down the whole page.
func TestListMovies_NullColumns(t *testing.T) {
	database := newTestDB(t)
	ts := time.Now().UTC().Format("2006-01-02T15:04:05Z")

	if _, err := database.Exec(
		`INSERT INTO movies (canonical_title, created_at, updated_at) VALUES (?, ?, ?)`,
		"Null List", ts, ts,
	); err != nil {
		t.Fatalf("insert movie with NULL columns: %v", err)
	}
	seedMovie(t, database, db.MovieRow{CanonicalTitle: "Real Movie", Year: 2001})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies")
	requireStatus(t, rec, http.StatusOK)

	got := decode[listResponse](t, rec)
	if got.Count != 2 {
		t.Fatalf("count: got %d want 2", got.Count)
	}
	if got.Movies[0].CanonicalTitle != "Null List" {
		t.Fatalf("first title: got %q want %q", got.Movies[0].CanonicalTitle, "Null List")
	}
	if got.Movies[0].ScoreIMDB != 0 {
		t.Errorf("NULL score_imdb must decode as 0, got %v", got.Movies[0].ScoreIMDB)
	}
}

// ---------------------------------------------------------------------------
// GET /api/v1/movies/:id/versions
// ---------------------------------------------------------------------------

type versionsResponse struct {
	Versions []v1.VersionInfo `json:"versions"`
	Count    int              `json:"count"`
}

func TestGetMovieVersions_OrderedByPath(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Multi Version", Year: 2010})

	// Inserted out of alphabetical order to prove the ORDER BY file_path clause.
	second := seedVersion(t, database, db.VersionRow{
		MovieID: movieID, EndpointID: "nas", DirectoryPath: "/b", FilePath: "/b/z-movie.mkv",
		RemoteURL: "smb://nas/b/z-movie.mkv", Quality: "1080p", ProcessingStatus: "complete",
	})
	first := seedVersion(t, database, db.VersionRow{
		MovieID: movieID, EndpointID: "nas", DirectoryPath: "/a", FilePath: "/a/a-movie.mkv",
		RemoteURL: "smb://nas/a/a-movie.mkv", Quality: "2160p", ProcessingStatus: "pending",
	})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies/"+itoa(movieID)+"/versions")
	requireStatus(t, rec, http.StatusOK)

	got := decode[versionsResponse](t, rec)
	if got.Count != 2 || len(got.Versions) != 2 {
		t.Fatalf("count: got %d want 2", got.Count)
	}
	if got.Versions[0].ID != first || got.Versions[1].ID != second {
		t.Fatalf("order: got ids [%d %d] want [%d %d]",
			got.Versions[0].ID, got.Versions[1].ID, first, second)
	}
	if got.Versions[0].Quality != "2160p" || got.Versions[0].ProcessingStatus != "pending" {
		t.Errorf("first version: got quality=%q status=%q",
			got.Versions[0].Quality, got.Versions[0].ProcessingStatus)
	}
	if got.Versions[1].RemoteURL != "smb://nas/b/z-movie.mkv" {
		t.Errorf("remote_url: got %q", got.Versions[1].RemoteURL)
	}
}

func TestGetMovieVersions_UnknownMovieIsEmptyList(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/movies/999/versions")
	requireStatus(t, rec, http.StatusOK)

	got := decode[versionsResponse](t, rec)
	if got.Count != 0 || len(got.Versions) != 0 {
		t.Fatalf("count: got %d want 0 for an unknown movie", got.Count)
	}
}

func TestGetMovieVersions_InvalidID(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/movies/abc/versions")
	requireStatus(t, rec, http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// GET /api/v1/versions/:id
// ---------------------------------------------------------------------------

func TestGetVersion_Found(t *testing.T) {
	database := newTestDB(t)
	_, versionID := seedMovieWithVersion(t, database, "Version Detail")
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/versions/"+itoa(versionID))
	requireStatus(t, rec, http.StatusOK)

	got := decode[v1.VersionInfo](t, rec)
	if got.ID != versionID {
		t.Errorf("id: got %d want %d", got.ID, versionID)
	}
	if got.FilePath != "/media/Version Detail/movie.mkv" {
		t.Errorf("file_path: got %q", got.FilePath)
	}
	if got.QualityScore != 90 || got.QualityLabel != "BluRay" {
		t.Errorf("quality: got %d/%q", got.QualityScore, got.QualityLabel)
	}
	if got.ProcessingStatus != "complete" {
		t.Errorf("processing_status: got %q want complete", got.ProcessingStatus)
	}
}

func TestGetVersion_NotFound(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/versions/777")
	requireStatus(t, rec, http.StatusNotFound)

	body := decode[map[string]string](t, rec)
	if body["error"] != "version not found" {
		t.Fatalf("error: got %q", body["error"])
	}
}

func TestGetVersion_InvalidID(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/versions/nope")
	requireStatus(t, rec, http.StatusBadRequest)

	body := decode[map[string]string](t, rec)
	if body["error"] != "invalid version id" {
		t.Fatalf("error: got %q", body["error"])
	}
}

// ---------------------------------------------------------------------------
// GET /api/v1/versions/:id/streams
// ---------------------------------------------------------------------------

type streamsResponse struct {
	Streams []v1.StreamInfo `json:"streams"`
	Count   int             `json:"count"`
}

func TestGetVersionStreams_ReturnsSeededStreams(t *testing.T) {
	database := newTestDB(t)
	_, versionID := seedMovieWithVersion(t, database, "Streams")

	seedStream(t, database, db.VideoStreamRow{
		VersionID: versionID, StreamIndex: 0, StreamType: "video", CodecName: "hevc",
		CodecLongName: "H.265 / HEVC", Profile: "Main 10", Level: "153", Width: 3840, Height: 2160,
		Bitrate: 52_000_000, Framerate: 23.976, PixFmt: "yuv420p10le",
		ColorSpace: "bt2020nc", ColorPrimaries: "bt2020", ColorTransfer: "smpte2084",
		HDRType: "HDR10", DurationSeconds: 7200.5, Tags: `{"language":"und"}`,
	})
	seedStream(t, database, db.VideoStreamRow{
		VersionID: versionID, StreamIndex: 1, StreamType: "audio", CodecName: "truehd",
		Profile: "Dolby TrueHD + Atmos", Channels: 8, ChannelLayout: "7.1", SampleRate: 48000,
		Language: "eng", Title: "Surround 7.1", DefaultTrack: true, DurationSeconds: 7200.5,
		Tags: `{"language":"eng"}`,
	})
	seedStream(t, database, db.VideoStreamRow{
		VersionID: versionID, StreamIndex: 2, StreamType: "subtitle", CodecName: "subrip",
		Language: "eng", Title: "English SDH", HearingImpaired: true, ForcedTrack: false,
		DurationSeconds: 7200.5, Tags: `{"language":"eng"}`,
	})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/versions/"+itoa(versionID)+"/streams")
	requireStatus(t, rec, http.StatusOK)

	got := decode[streamsResponse](t, rec)
	if got.Count != 3 || len(got.Streams) != 3 {
		t.Fatalf("count: got %d want 3", got.Count)
	}

	// ORDER BY stream_type, stream_index => audio(1), subtitle(2), video(0)
	wantOrder := []string{"audio", "subtitle", "video"}
	for i, want := range wantOrder {
		if got.Streams[i].StreamType != want {
			t.Fatalf("stream[%d].stream_type: got %q want %q", i, got.Streams[i].StreamType, want)
		}
	}

	audio := got.Streams[0]
	if audio.CodecName != "truehd" || audio.Channels != 8 || audio.ChannelLayout != "7.1" {
		t.Errorf("audio stream: got %#v", audio)
	}
	if audio.SampleRate != 48000 || audio.Language != "eng" || !audio.DefaultTrack {
		t.Errorf("audio flags: got sample_rate=%d language=%q default=%v",
			audio.SampleRate, audio.Language, audio.DefaultTrack)
	}

	subtitle := got.Streams[1]
	if !subtitle.HearingImpaired || subtitle.ForcedTrack {
		t.Errorf("subtitle flags: got hearing_impaired=%v forced=%v",
			subtitle.HearingImpaired, subtitle.ForcedTrack)
	}

	video := got.Streams[2]
	if video.Width != 3840 || video.Height != 2160 || video.CodecName != "hevc" {
		t.Errorf("video stream: got %#v", video)
	}
	if video.HDRType != "HDR10" || video.ColorTransfer != "smpte2084" || video.PixFmt != "yuv420p10le" {
		t.Errorf("video HDR fields: got hdr=%q transfer=%q pix_fmt=%q",
			video.HDRType, video.ColorTransfer, video.PixFmt)
	}
	if video.Bitrate != 52_000_000 || video.Framerate != 23.976 {
		t.Errorf("video bitrate/framerate: got %d/%v", video.Bitrate, video.Framerate)
	}
	if video.DurationSeconds != 7200.5 {
		t.Errorf("duration_seconds: got %v want 7200.5", video.DurationSeconds)
	}
}

func TestGetVersionStreams_NoStreams(t *testing.T) {
	database := newTestDB(t)
	_, versionID := seedMovieWithVersion(t, database, "No Streams")
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/versions/"+itoa(versionID)+"/streams")
	requireStatus(t, rec, http.StatusOK)

	got := decode[streamsResponse](t, rec)
	if got.Count != 0 {
		t.Fatalf("count: got %d want 0", got.Count)
	}
}

func TestGetVersionStreams_InvalidID(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/versions/x/streams")
	requireStatus(t, rec, http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// GET /api/v1/search
// ---------------------------------------------------------------------------

type searchResponse struct {
	Query  string             `json:"query"`
	Movies []v1.MovieListItem `json:"movies"`
	Count  int                `json:"count"`
}

func TestSearchMovies_ByTitle(t *testing.T) {
	database := newTestDB(t)
	seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "The Matrix", Year: 1999, Plot: "A hacker learns the truth.",
	})
	seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "Matrix Reloaded", Year: 2003, Plot: "Neo returns.",
	})
	seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "Unrelated", Year: 2001, Plot: "Nothing to see.",
	})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/search?q=matrix")
	requireStatus(t, rec, http.StatusOK)

	got := decode[searchResponse](t, rec)
	if got.Query != "matrix" {
		t.Errorf("query echo: got %q", got.Query)
	}
	if got.Count != 2 || len(got.Movies) != 2 {
		t.Fatalf("count: got %d want 2", got.Count)
	}
	if got.Movies[0].CanonicalTitle != "Matrix Reloaded" || got.Movies[1].CanonicalTitle != "The Matrix" {
		t.Fatalf("matches: got [%q %q] want [Matrix Reloaded The Matrix]",
			got.Movies[0].CanonicalTitle, got.Movies[1].CanonicalTitle)
	}
}

func TestSearchMovies_ByPlot(t *testing.T) {
	database := newTestDB(t)
	seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "Obscure Title", Year: 2005, Plot: "A documentary about submersibles.",
	})
	seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "Another", Year: 2006, Plot: "A comedy.",
	})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/search?q=submersibles")
	requireStatus(t, rec, http.StatusOK)

	got := decode[searchResponse](t, rec)
	if got.Count != 1 || got.Movies[0].CanonicalTitle != "Obscure Title" {
		t.Fatalf("plot match: got %#v", got.Movies)
	}
}

func TestSearchMovies_NoMatch(t *testing.T) {
	database := newTestDB(t)
	seedMovie(t, database, db.MovieRow{CanonicalTitle: "The Matrix", Year: 1999})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/search?q=zzzznotfound")
	requireStatus(t, rec, http.StatusOK)

	got := decode[searchResponse](t, rec)
	if got.Count != 0 || len(got.Movies) != 0 {
		t.Fatalf("count: got %d want 0", got.Count)
	}
}

func TestSearchMovies_EmptyQuery(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/search?q=")
	requireStatus(t, rec, http.StatusBadRequest)

	body := decode[map[string]string](t, rec)
	if body["error"] != "missing query parameter q" {
		t.Fatalf("error: got %q", body["error"])
	}

	// Missing parameter entirely takes the same path.
	rec = do(t, router, http.MethodGet, "/api/v1/search")
	requireStatus(t, rec, http.StatusBadRequest)
}

func TestSearchMovies_Limit(t *testing.T) {
	database := newTestDB(t)
	for _, title := range []string{"Star One", "Star Two", "Star Three"} {
		seedMovie(t, database, db.MovieRow{CanonicalTitle: title, Year: 2000})
	}
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/search?q=Star&limit=2")
	requireStatus(t, rec, http.StatusOK)

	got := decode[searchResponse](t, rec)
	if got.Count != 2 {
		t.Fatalf("count: got %d want 2 (limit honoured)", got.Count)
	}
}

// ---------------------------------------------------------------------------
// GET /api/v1/stats
// ---------------------------------------------------------------------------

func TestStats_CountersMatchSeededRows(t *testing.T) {
	database := newTestDB(t)

	// Movie A: enriched, has a poster, 2 versions (one complete w/ cover, one pending).
	movieA := seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "Stats A", Year: 2000, PosterPath: "/a.jpg", EnrichmentStatus: "complete",
	})
	seedVersion(t, database, db.VersionRow{
		MovieID: movieA, EndpointID: "nas", DirectoryPath: "/a", FilePath: "/a/1.mkv",
		RemoteURL: "smb://nas/a/1.mkv", CoverPath: "/covers/a.jpg", ProcessingStatus: "complete",
	})
	seedVersion(t, database, db.VersionRow{
		MovieID: movieA, EndpointID: "nas", DirectoryPath: "/a", FilePath: "/a/2.mkv",
		RemoteURL: "smb://nas/a/2.mkv", CoverPath: "", ProcessingStatus: "pending",
	})

	// Movie B: not enriched, no poster, 1 complete version with no cover.
	movieB := seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "Stats B", Year: 2001, EnrichmentStatus: "pending",
	})
	seedVersion(t, database, db.VersionRow{
		MovieID: movieB, EndpointID: "nas", DirectoryPath: "/b", FilePath: "/b/1.mkv",
		RemoteURL: "smb://nas/b/1.mkv", ProcessingStatus: "complete",
	})

	router := newTestRouter(database)
	rec := do(t, router, http.MethodGet, "/api/v1/stats")
	requireStatus(t, rec, http.StatusOK)

	got := decode[v1.CatalogStats](t, rec)
	want := v1.CatalogStats{
		MovieCount:         2,
		VersionCount:       3,
		CompleteMovies:     1,
		IncompleteMovies:   1,
		CompleteVersions:   2,
		IncompleteVersions: 1,
		MissingCovers:      2, // version 2 of A (''), version 1 of B ('' after insert)
		MissingPosters:     1, // movie B
		APIKeysConfigured:  4,
	}
	if got != want {
		t.Fatalf("stats mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestStats_EmptyDB(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/stats")
	requireStatus(t, rec, http.StatusOK)

	got := decode[v1.CatalogStats](t, rec)
	if got.MovieCount != 0 || got.VersionCount != 0 {
		t.Fatalf("empty stats: got movies=%d versions=%d", got.MovieCount, got.VersionCount)
	}
	if got.MissingCovers != 0 || got.MissingPosters != 0 {
		t.Fatalf("empty stats missing counts: got covers=%d posters=%d",
			got.MissingCovers, got.MissingPosters)
	}
	if got.APIKeysConfigured != 4 {
		t.Fatalf("api_keys_configured: got %d want 4", got.APIKeysConfigured)
	}
}

// ---------------------------------------------------------------------------
// GET /api/v1/provider-states
// ---------------------------------------------------------------------------

func TestProviderStates_ReturnsSeededStates(t *testing.T) {
	database := newTestDB(t)

	// Create a healthy row and a cooling_down row through the real manager.
	psm := db.NewProviderStateManager(database)
	if _, err := psm.GetProviderState("omdb"); err != nil {
		t.Fatalf("create omdb provider state: %v", err)
	}
	if _, err := psm.GetProviderState("tmdb"); err != nil {
		t.Fatalf("create tmdb provider state: %v", err)
	}
	if err := psm.UpdateProviderStateAfterFailure("tmdb", 429, "rate limit exceeded"); err != nil {
		t.Fatalf("mark tmdb as failing: %v", err)
	}

	router := newTestRouter(database)
	rec := do(t, router, http.MethodGet, "/api/v1/provider-states")
	requireStatus(t, rec, http.StatusOK)

	got := decode[[]v1.ProviderStateInfo](t, rec)
	if len(got) != 2 {
		t.Fatalf("provider count: got %d want 2 (%#v)", len(got), got)
	}

	// Ordered by provider_name => omdb, tmdb.
	if got[0].ProviderName != "omdb" || got[1].ProviderName != "tmdb" {
		t.Fatalf("order: got [%q %q] want [omdb tmdb]", got[0].ProviderName, got[1].ProviderName)
	}
	if got[0].State != db.ProviderStateHealthy {
		t.Errorf("omdb state: got %q want %q", got[0].State, db.ProviderStateHealthy)
	}
	if got[1].State != db.ProviderStateCoolingDown {
		t.Errorf("tmdb state: got %q want %q", got[1].State, db.ProviderStateCoolingDown)
	}
	if got[1].LastErrorCode == nil || *got[1].LastErrorCode != 429 {
		t.Errorf("tmdb last_error_code: got %v want 429", got[1].LastErrorCode)
	}
	if got[1].LastErrorMessage != "rate limit exceeded" {
		t.Errorf("tmdb last_error_message: got %q", got[1].LastErrorMessage)
	}
	if got[1].ConsecutiveFailures != 1 {
		t.Errorf("tmdb consecutive_failures: got %d want 1", got[1].ConsecutiveFailures)
	}
	for _, ps := range got {
		if _, err := time.Parse(time.RFC3339, ps.CooldownUntil); err != nil {
			t.Errorf("%s cooldown_until %q is not RFC3339: %v", ps.ProviderName, ps.CooldownUntil, err)
		}
	}
}

func TestProviderStates_Empty(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/provider-states")
	requireStatus(t, rec, http.StatusOK)

	got := decode[[]v1.ProviderStateInfo](t, rec)
	if len(got) != 0 {
		t.Fatalf("provider count: got %d want 0", len(got))
	}
}

// ---------------------------------------------------------------------------
// POST /api/v1/movies/:id/reprocess
// ---------------------------------------------------------------------------

func TestReprocessMovie_FlipsProcessingStatus(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{
		CanonicalTitle: "Reprocess Me", Year: 2015, EnrichmentStatus: "complete",
	})
	v1ID := seedVersion(t, database, db.VersionRow{
		MovieID: movieID, EndpointID: "nas", DirectoryPath: "/r", FilePath: "/r/1.mkv",
		RemoteURL: "smb://nas/r/1.mkv", ProcessingStatus: "complete",
	})
	v2ID := seedVersion(t, database, db.VersionRow{
		MovieID: movieID, EndpointID: "nas", DirectoryPath: "/r", FilePath: "/r/2.mkv",
		RemoteURL: "smb://nas/r/2.mkv", ProcessingStatus: "failed",
	})
	// Give the versions a non-null analyzed_at so the reset is observable.
	if _, err := database.Exec(
		`UPDATE movie_versions SET analyzed_at = '2024-01-01T00:00:00Z' WHERE movie_id = ?`, movieID,
	); err != nil {
		t.Fatalf("seed analyzed_at: %v", err)
	}
	router := newTestRouter(database)

	rec := do(t, router, http.MethodPost, "/api/v1/movies/"+itoa(movieID)+"/reprocess")
	requireStatus(t, rec, http.StatusOK)

	body := decode[map[string]any](t, rec)
	if int(body["movie_id"].(float64)) != int(movieID) {
		t.Errorf("movie_id: got %v want %d", body["movie_id"], movieID)
	}
	if body["status"] != "reprocessing_queued" {
		t.Errorf("status: got %v want reprocessing_queued", body["status"])
	}
	if int(body["versions_reset"].(float64)) != 2 {
		t.Errorf("versions_reset: got %v want 2", body["versions_reset"])
	}

	// Assert on real DB state after the mutation.
	for _, id := range []int64{v1ID, v2ID} {
		var status, analyzedAt string
		if err := database.QueryRow(
			`SELECT processing_status, COALESCE(analyzed_at, '<null>') FROM movie_versions WHERE id = ?`, id,
		).Scan(&status, &analyzedAt); err != nil {
			t.Fatalf("read version %d: %v", id, err)
		}
		if status != "pending" {
			t.Errorf("version %d processing_status: got %q want pending", id, status)
		}
		if analyzedAt != "" {
			t.Errorf("version %d analyzed_at: got %q want cleared", id, analyzedAt)
		}
	}

	var enrichment string
	if err := database.QueryRow(
		`SELECT enrichment_status FROM movies WHERE id = ?`, movieID,
	).Scan(&enrichment); err != nil {
		t.Fatalf("read movie enrichment_status: %v", err)
	}
	if enrichment != "pending" {
		t.Errorf("movie enrichment_status: got %q want pending", enrichment)
	}

	// And the API agrees with the DB afterwards.
	rec = do(t, router, http.MethodGet, "/api/v1/versions/"+itoa(v1ID))
	requireStatus(t, rec, http.StatusOK)
	version := decode[v1.VersionInfo](t, rec)
	if version.ProcessingStatus != "pending" {
		t.Errorf("GET version processing_status: got %q want pending", version.ProcessingStatus)
	}
	// The handler clears analyzed_at by writing '', so the API must report it as
	// unset (nil) or empty — never a stale timestamp.
	if version.AnalyzedAt != nil && *version.AnalyzedAt != "" {
		t.Errorf("GET version analyzed_at: got %q want cleared", *version.AnalyzedAt)
	}
}

func TestReprocessMovie_UnknownIDIs404(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodPost, "/api/v1/movies/123456/reprocess")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status: got %d want 404 (body: %s)", rec.Code, rec.Body.String())
	}

	body := decode[map[string]string](t, rec)
	if body["error"] != "movie not found" {
		t.Fatalf("error: got %q want %q", body["error"], "movie not found")
	}
}

func TestReprocessMovie_InvalidID(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodPost, "/api/v1/movies/abc/reprocess")
	requireStatus(t, rec, http.StatusBadRequest)

	body := decode[map[string]string](t, rec)
	if body["error"] != "invalid movie id" {
		t.Fatalf("error: got %q", body["error"])
	}
}

func TestReprocessMovie_MovieWithoutVersions(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Lonely", Year: 2019})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodPost, "/api/v1/movies/"+itoa(movieID)+"/reprocess")
	requireStatus(t, rec, http.StatusOK)

	body := decode[map[string]any](t, rec)
	if int(body["versions_reset"].(float64)) != 0 {
		t.Fatalf("versions_reset: got %v want 0", body["versions_reset"])
	}
}

// TestReprocessMovie_GetIsNotAllowed proves the verb is enforced by the router.
func TestReprocessMovie_GetIsNotAllowed(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Verb Check", Year: 2019})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/movies/"+itoa(movieID)+"/reprocess")
	requireStatus(t, rec, http.StatusNotFound)
}

// ---------------------------------------------------------------------------
// GET /api/v1/covers/:movie_id
// ---------------------------------------------------------------------------

func TestCover_ServesFileOnDisk(t *testing.T) {
	database := newTestDB(t)
	movieID, versionID := seedMovieWithVersion(t, database, "With Cover")

	coverPath := filepath.Join(uniqueAssetsSubdir(t), "cover.jpg")
	coverBytes := []byte("\xff\xd8\xff\xe0 cover bytes")
	if err := os.WriteFile(coverPath, coverBytes, 0o600); err != nil {
		t.Fatalf("write cover: %v", err)
	}
	if _, err := database.Exec(`UPDATE movie_versions SET cover_path = ? WHERE id = ?`, coverPath, versionID); err != nil {
		t.Fatalf("set cover_path: %v", err)
	}
	seedAsset(t, database, versionID, "cover", coverPath)

	router := newTestRouter(database)
	rec := do(t, router, http.MethodGet, "/api/v1/covers/"+itoa(movieID))
	requireStatus(t, rec, http.StatusOK)

	if got := rec.Body.Bytes(); string(got) != string(coverBytes) {
		t.Fatalf("body: got %q want %q", got, coverBytes)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/jpeg") {
		t.Errorf("content-type: got %q want image/jpeg", ct)
	}
}

// TestCover_MissingFileOnDisk must not 500: the catalogue can legitimately point at
// a cover that has not been downloaded yet.
func TestCover_MissingFileOnDisk(t *testing.T) {
	database := newTestDB(t)
	movieID, versionID := seedMovieWithVersion(t, database, "Cover Gone")

	missing := filepath.Join(t.TempDir(), "does-not-exist.jpg")
	if _, err := database.Exec(`UPDATE movie_versions SET cover_path = ? WHERE id = ?`, missing, versionID); err != nil {
		t.Fatalf("set cover_path: %v", err)
	}
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/covers/"+itoa(movieID))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status for missing cover file: got %d want 404 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestCover_NoCoverPathIs404(t *testing.T) {
	database := newTestDB(t)
	movieID, _ := seedMovieWithVersion(t, database, "No Cover")
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/covers/"+itoa(movieID))
	requireStatus(t, rec, http.StatusNotFound)

	body := decode[map[string]string](t, rec)
	if body["error"] != "no cover for this movie" {
		t.Fatalf("error: got %q", body["error"])
	}
}

func TestCover_UnknownMovieIs404(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/covers/999")
	requireStatus(t, rec, http.StatusNotFound)
}

func TestCover_InvalidIDIs400(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/covers/abc")
	requireStatus(t, rec, http.StatusBadRequest)

	body := decode[map[string]string](t, rec)
	if body["error"] != "invalid movie id" {
		t.Fatalf("error: got %q", body["error"])
	}
}

// ---------------------------------------------------------------------------
// GET /api/v1/artwork/:movie_id/:type
// ---------------------------------------------------------------------------

func TestArtwork_ServesLogoAndClearart(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Artwork", Year: 2012})

	dir := uniqueAssetsSubdir(t)
	logo := filepath.Join(dir, "logo.png")
	clearart := filepath.Join(dir, "clearart.png")
	for _, p := range []string{logo, clearart} {
		if err := os.WriteFile(p, []byte("PNGDATA:"+filepath.Base(p)), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	if _, err := database.Exec(
		`UPDATE movies SET logo_path = ?, clearart_path = ? WHERE id = ?`, logo, clearart, movieID,
	); err != nil {
		t.Fatalf("set artwork paths: %v", err)
	}
	router := newTestRouter(database)

	cases := []struct {
		artType string
		body    string
	}{
		{"logo", "PNGDATA:logo.png"},
		{"clearart", "PNGDATA:clearart.png"},
	}
	for _, tc := range cases {
		t.Run(tc.artType, func(t *testing.T) {
			rec := do(t, router, http.MethodGet, "/api/v1/artwork/"+itoa(movieID)+"/"+tc.artType)
			requireStatus(t, rec, http.StatusOK)
			if rec.Body.String() != tc.body {
				t.Fatalf("body: got %q want %q", rec.Body.String(), tc.body)
			}
		})
	}
}

func TestArtwork_MissingFileOnDisk(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Artwork Gone", Year: 2012})
	missing := filepath.Join(t.TempDir(), "gone.png")
	if _, err := database.Exec(`UPDATE movies SET logo_path = ? WHERE id = ?`, missing, movieID); err != nil {
		t.Fatalf("set logo_path: %v", err)
	}
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/artwork/"+itoa(movieID)+"/logo")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status for missing logo file: got %d want 404 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestArtwork_NoPathIs404(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "No Artwork", Year: 2012})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/artwork/"+itoa(movieID)+"/discart")
	requireStatus(t, rec, http.StatusNotFound)

	body := decode[map[string]string](t, rec)
	if body["error"] != "no artwork for this movie" {
		t.Fatalf("error: got %q", body["error"])
	}
}

func TestArtwork_InvalidTypeIs400(t *testing.T) {
	database := newTestDB(t)
	movieID := seedMovie(t, database, db.MovieRow{CanonicalTitle: "Bad Art Type", Year: 2012})
	router := newTestRouter(database)

	rec := do(t, router, http.MethodGet, "/api/v1/artwork/"+itoa(movieID)+"/banner")
	requireStatus(t, rec, http.StatusBadRequest)

	body := decode[map[string]string](t, rec)
	if body["error"] != "invalid art type" {
		t.Fatalf("error: got %q", body["error"])
	}
}

func TestArtwork_InvalidIDIs400(t *testing.T) {
	router := newTestRouter(newTestDB(t))

	rec := do(t, router, http.MethodGet, "/api/v1/artwork/xyz/logo")
	requireStatus(t, rec, http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// End-to-end over a real TCP listener (proves the whole stack, not just the recorder)
// ---------------------------------------------------------------------------

func TestServerOverRealListener(t *testing.T) {
	database := newTestDB(t)
	seedMovie(t, database, db.MovieRow{CanonicalTitle: "Over The Wire", Year: 2004})

	srv := httptest.NewServer(newTestRouter(database))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/movies")
	if err != nil {
		t.Fatalf("GET /api/v1/movies: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type: got %q want application/json", ct)
	}

	var got listResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if got.Count != 1 || got.Movies[0].CanonicalTitle != "Over The Wire" {
		t.Fatalf("payload: got %#v", got)
	}
}

// itoa keeps route construction readable in every assertion.
func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
