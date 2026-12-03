package apicontract_test

// The harness the live checks run on: a real gin.Engine over a real SQLite database in
// t.TempDir(), wired exactly as cmd/api-gin/main.go wires it.
//
// WHY a real router and a real database rather than a fake: the question these checks answer
// is "does the running service send what the contract promises". A hand-built response proves
// only that a fixture matches a schema. Going through gin means route matching and parameter
// parsing are exercised too, and going through the real write path (db.UpsertMovieTx and
// friends) means the JSON's types are the database's types.
//
// The one thing this harness cannot share with main() is main() itself: the router is built
// inline inside an unexported main. Mirrored wiring is therefore unavoidable, so it is guarded
// rather than trusted — TestHarnessRegistersExactlyTheServersRoutes compares the routes this
// harness registers against the registrations parsed out of cmd/api-gin/main.go, and fails when
// the two disagree. A silent divergence between the harness and the server would make every
// live check below prove something about a service nobody runs.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	v1 "llm-catalog/internal/api/v1"
	"llm-catalog/internal/apicontract"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/providerruntime"
	"llm-catalog/pkg/provider"
)

// pngBytes is a 1x1 PNG. It exists so the cover and artwork endpoints are exercised on their
// success path with real image bytes: a stored path that does not exist would only ever prove
// that the 404 branch works, and the contract's binary media types are the point of those two
// endpoints.
var pngBytes = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

// liveService is one runnable instance of the catalogue service.
type liveService struct {
	router   *gin.Engine
	database *sql.DB

	// assetsRoot is what the cover and artwork handlers validate stored paths against.
	assetsRoot string

	// The ids of the rows the harness seeded, so path parameters in the live cases point at
	// rows that exist rather than at integers that happen to be free.
	movieID         int64
	versionID       int64
	mutationMovieID int64

	// providerIDs are the providers the real wiring registered, in the order the API lists
	// them. The provider keys are not an enum in the contract, so a caller has to discover
	// them; the harness does what a client would do.
	providerIDs []string
}

// newLiveService builds and seeds one service instance.
func newLiveService(t *testing.T) *liveService {
	t.Helper()
	gin.SetMode(gin.TestMode)

	root := t.TempDir()
	assetsRoot := filepath.Join(root, "assets")
	if err := os.MkdirAll(assetsRoot, 0o755); err != nil {
		t.Fatalf("create assets root %q: %v", assetsRoot, err)
	}

	database, err := db.Open(filepath.Join(root, "catalog.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() {
		// The internal-fault test closes the database on purpose, so a second close is
		// expected and its error carries no information.
		_ = database.Close()
	})
	if err := db.Migrate(database); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	service := &liveService{database: database, assetsRoot: assetsRoot}
	service.router = service.buildRouter(t)
	service.seed(t)
	service.providerIDs = service.listProviderIDs(t)
	return service
}

// buildRouter mirrors the router cmd/api-gin/main.go builds.
//
// The provider registry is built from a zero configuration on purpose: every built-in provider
// is then registered but switched off with an actionable reason, which is a real state of a
// real deployment (a fresh install without API keys) and exercises the contract's `disabled`
// health state and its enum of capabilities. No provider call is ever made.
func (s *liveService) buildRouter(t *testing.T) *gin.Engine {
	t.Helper()

	cfg := &config.Config{}
	registry := provider.NewRegistry(db.NewProviderSettingsStore(s.database))
	if err := providerruntime.RegisterDefaults(context.Background(), registry, cfg,
		providerruntime.HealthFromDatabase(s.database),
		providerruntime.DatabaseChatExecutor(s.database, cfg)); err != nil {
		t.Fatalf("providerruntime.RegisterDefaults: %v", err)
	}
	if err := registry.Load(context.Background()); err != nil {
		t.Fatalf("registry.Load: %v", err)
	}
	providerAPI := v1.NewProviderAPI(registry).
		WithFailureReset(func(ctx context.Context, id string) error {
			return providerruntime.ClearFailureState(ctx, s.database, id)
		})

	router := gin.New()
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	v1group := router.Group("/api/v1")
	{
		v1group.GET("/movies", v1.HandleListMovies(s.database))
		v1group.GET("/movies/:id", v1.HandleGetMovie(s.database))
		v1group.GET("/movies/:id/versions", v1.HandleGetMovieVersions(s.database))
		v1group.GET("/versions/:id", v1.HandleGetVersion(s.database))
		v1group.GET("/versions/:id/streams", v1.HandleGetVersionStreams(s.database))
		v1group.GET("/search", v1.HandleSearchMovies(s.database))
		v1group.GET("/stats", v1.HandleStats(s.database))
		v1group.GET("/provider-states", v1.HandleProviderStates(s.database))
		v1group.GET("/providers", providerAPI.List)
		v1group.GET("/providers/:id", providerAPI.Get)
		v1group.PATCH("/providers/:id", providerAPI.Patch)
		v1group.GET("/covers/:movie_id", v1.HandleCover(s.database, s.assetsRoot))
		v1group.GET("/artwork/:movie_id/:type", v1.HandleArtwork(s.database, s.assetsRoot))
		v1group.POST("/movies/:id/reprocess", v1.HandleReprocessMovie(s.database))
	}
	return router
}

// listProviderIDs reads the provider keys the way a client must: from the API.
func (s *liveService) listProviderIDs(t *testing.T) []string {
	t.Helper()

	rec := s.request(http.MethodGet, "/api/v1/providers", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/providers: got %d, body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Providers []struct {
			ID string `json:"id"`
		} `json:"providers"`
	}
	decodeJSON(t, rec, &body)
	ids := make([]string, 0, len(body.Providers))
	for _, entry := range body.Providers {
		ids = append(ids, entry.ID)
	}
	if len(ids) == 0 {
		t.Fatal("the registry reported no providers, so the provider endpoints would be " +
			"validated against an empty list and prove almost nothing")
	}
	return ids
}

// seed inserts the rows the live cases read.
//
// The movie is given every metadata field the contract describes, not just the ones needed to
// avoid a null: the nested cast/crew arrays and the several numeric scores are the parts of
// MovieDetail a schema check can actually get wrong, and they are only exercised when the row
// carries them.
func (s *liveService) seed(t *testing.T) {
	t.Helper()

	coverPath := filepath.Join(s.assetsRoot, "cover.png")
	logoPath := filepath.Join(s.assetsRoot, "logo.png")
	for _, path := range []string{coverPath, logoPath} {
		if err := os.WriteFile(path, pngBytes, 0o600); err != nil {
			t.Fatalf("write %q: %v", path, err)
		}
	}

	s.movieID, s.versionID = s.insertMovie(t, db.MovieRow{
		CanonicalTitle:      "The Shawshank Redemption",
		OriginalTitle:       "The Shawshank Redemption",
		Year:                1994,
		TMDBID:              278,
		IMDBID:              "tt0111161",
		Plot:                "Two imprisoned men bond over a number of years.",
		Tagline:             "Fear can hold you prisoner. Hope can set you free.",
		Language:            "en",
		Genres:              `["Drama","Crime"]`,
		Keywords:            `["prison","hope","friendship"]`,
		Cast:                `[{"name":"Tim Robbins","character":"Andy Dufresne","order":0,"profile_path":""},{"name":"Morgan Freeman","character":"Ellis Boyd Redding","order":1,"profile_path":""}]`,
		Crew:                `[{"name":"Frank Darabont","department":"Directing","job":"Director","profile_path":""}]`,
		Actors:              "Tim Robbins, Morgan Freeman",
		ScoreIMDB:           9.3,
		ScoreRottenTomatoes: 91,
		ScoreMetacritic:     82,
		ScoreTMDb:           8.7,
		Runtime:             142,
		Certification:       "R",
		ReleaseDates:        `{"US":"1994-10-14"}`,
		PosterPath:          "",
		BackdropPath:        "",
		LogoPath:            logoPath,
		ClearartPath:        "https://assets.fanart.tv/clearart.png",
		DiscartPath:         "",
		EnrichmentStatus:    "complete",
		EnrichmentVersion:   2,
		LastEnrichedAt:      "2026-01-02T03:04:05Z",
		EnrichmentSources:   `["tmdb","omdb"]`,
		TotalVersions:       1,
	}, db.VersionRow{
		EndpointID:        "local",
		DirectoryPath:     "/media/The Shawshank Redemption",
		FilePath:          "/media/The Shawshank Redemption/movie.mkv",
		RemoteURL:         "smb://nas/media/The Shawshank Redemption/movie.mkv",
		Quality:           "1080p",
		QualityLabel:      "BluRay",
		QualityScore:      90,
		SubtitleLanguages: "en,de",
		CoverPath:         coverPath,
		VideoCodec:        "h264",
		VideoProfile:      "High",
		VideoBitrate:      8000000,
		VideoFramerate:    23.976,
		VideoResolution:   "1920x1080",
		ContainerFormat:   "mkv",
		OverallBitrate:    9000000,
		DurationSeconds:   8520.5,
		Fingerprint:       "sha256:0123456789abcdef",
		ProcessingStatus:  "complete",
		AnalyzedAt:        "2026-01-02T03:04:05Z",
	})

	s.insertStream(t, db.VideoStreamRow{
		VersionID:       s.versionID,
		StreamIndex:     0,
		StreamType:      "video",
		CodecName:       "h264",
		CodecLongName:   "H.264 / AVC / MPEG-4 AVC",
		Profile:         "High",
		Level:           "41",
		Width:           1920,
		Height:          1080,
		Bitrate:         8000000,
		Framerate:       23.976,
		PixFmt:          "yuv420p",
		ColorSpace:      "bt709",
		ColorPrimaries:  "bt709",
		ColorTransfer:   "bt709",
		DurationSeconds: 8520.5,
	})
	s.insertStream(t, db.VideoStreamRow{
		VersionID:       s.versionID,
		StreamIndex:     1,
		StreamType:      "audio",
		CodecName:       "ac3",
		CodecLongName:   "ATSC A/52A (AC-3)",
		Profile:         "",
		Level:           "",
		Channels:        6,
		ChannelLayout:   "5.1(side)",
		SampleRate:      48000,
		Language:        "en",
		Title:           "Surround 5.1",
		DefaultTrack:    true,
		DurationSeconds: 8520.5,
	})

	// A second movie exists so the re-processing mutation has a row of its own: re-processing
	// resets the movie's status columns, and letting it touch the row the read cases assert on
	// would make those cases depend on execution order.
	s.mutationMovieID, _ = s.insertMovie(t, db.MovieRow{
		CanonicalTitle:   "A Movie Queued For Re-Processing",
		Year:             2001,
		EnrichmentStatus: "complete",
		TotalVersions:    0,
	}, db.VersionRow{})

	// One persisted provider failure state. Without it /api/v1/provider-states answers `null`
	// and the shape clients actually branch on — the optional last_error_* members and a real
	// cooldown — is never exercised.
	if err := db.NewProviderStateManager(s.database).UpdateProviderStateAfterFailure(
		"tmdb", 503, "upstream returned 503 Service Unavailable"); err != nil {
		t.Fatalf("seed provider state: %v", err)
	}
}

// insertMovie inserts a movie and, when version.FilePath is set, one version of it.
//
// It returns the ids it created so path parameters can point at rows that exist. Both are
// returned rather than stashed on the service, because a helper that recognised "the seeded
// movie" by its title would be a second, hidden coupling between the fixture and the cases.
func (s *liveService) insertMovie(t *testing.T, movie db.MovieRow, version db.VersionRow) (movieID, versionID int64) {
	t.Helper()

	tx, err := s.database.Begin()
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	movieID, err = db.UpsertMovieTx(tx, movie)
	if err != nil {
		t.Fatalf("db.UpsertMovieTx(%q): %v", movie.CanonicalTitle, err)
	}
	if version.FilePath != "" {
		version.MovieID = movieID
		versionID, err = db.InsertVersionTx(tx, version)
		if err != nil {
			t.Fatalf("db.InsertVersionTx(%q): %v", version.FilePath, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}
	return movieID, versionID
}

func (s *liveService) insertStream(t *testing.T, stream db.VideoStreamRow) {
	t.Helper()

	tx, err := s.database.Begin()
	if err != nil {
		t.Fatalf("begin stream transaction: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := db.InsertVideoStreamTx(tx, stream); err != nil {
		t.Fatalf("db.InsertVideoStreamTx(%d): %v", stream.StreamIndex, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit stream transaction: %v", err)
	}
}

// request issues one request through the real router.
//
// body is sent as an application/json entity when non-empty, which is how a client calls the
// one endpoint that reads a body.
func (s *liveService) request(method, target string, query map[string]string, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}

	request := httptest.NewRequest(method, target, reader)
	if len(query) > 0 {
		values := request.URL.Query()
		for name, value := range query {
			values.Set(name, value)
		}
		request.URL.RawQuery = values.Encode()
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}

	recorder := httptest.NewRecorder()
	s.router.ServeHTTP(recorder, request)
	return recorder
}

// TestHarnessRegistersExactlyTheServersRoutes guards the one thing this harness cannot share
// with the server: main() builds its router inline, so the registration table above is a mirror,
// not a call into production code.
//
// WHY it compares a *running* router against the router source: a static test of the mirror would
// only prove the text matches. Asking gin which routes it actually has catches what a text
// comparison cannot — a registration that would panic, a group prefix that resolves differently,
// or a route silently overwritten — and it fails on any divergence, so the live checks in this
// package can never be validating a service nobody runs.
func TestHarnessRegistersExactlyTheServersRoutes(t *testing.T) {
	service := newLiveService(t)

	sourceRoutes, err := apicontract.ParseRouterSource(readFile(t, routerFile))
	if err != nil {
		t.Fatalf("could not extract the server's routes from %s: %v", routerFile, err)
	}

	var registered []apicontract.Route
	for _, info := range service.router.Routes() {
		path, err := apicontract.NormalizePath(info.Path)
		if err != nil {
			t.Fatalf("the harness registered the path %q, which cannot be normalised: %v", info.Path, err)
		}
		registered = append(registered, apicontract.Route{Method: info.Method, Path: path})
	}
	if len(registered) == 0 {
		t.Fatal("the harness router registered no routes at all")
	}

	if drift := apicontract.CompareRoutes(registered, sourceRoutes); len(drift) > 0 {
		t.Fatalf("the test harness serves a different API than %s, so every live check in this "+
			"package would be validating a service nobody runs:%s", routerFile, describe(drift))
	}
	t.Logf("the harness and %s register the same %d routes", routerFile, len(registered))
}

// registrationLine matches a route registration and captures its handler expression, ignoring the
// arguments: the harness passes its own database handle where main() passes its local one, so the
// handler's identity is what can be compared, not the call's text.
var registrationLine = regexp.MustCompile(`(?m)^\s*(?:router|v1group)\.(GET|POST|PUT|PATCH|DELETE)\("([^"]+)",\s*([A-Za-z0-9_.]+)`)

// TestHarnessRegistersTheSameHandlersAsTheServer closes the gap the route comparison leaves open.
//
// WHY it is separate: comparing route tables proves the paths match, but a mirror could point
// /api/v1/movies at the wrong handler and every live check below would validate a handler the
// server does not use. Reading both registration lists and comparing the handler each path is
// bound to is the only check available: main() builds its router inline inside an unexported
// function, so there is nothing to call.
func TestHarnessRegistersTheSameHandlersAsTheServer(t *testing.T) {
	harness := registrationHandlers(t, "harness_test.go")
	server := registrationHandlers(t, routerFile)

	if len(server) == 0 {
		t.Fatalf("no registrations were read from %s, so this check proved nothing", routerFile)
	}
	for route, handler := range server {
		harnessHandler, registered := harness[route]
		if !registered {
			t.Errorf("the server registers %s but the harness does not", route)
			continue
		}
		if harnessHandler != handler {
			t.Errorf("the server binds %s to %s but the harness binds it to %s, so the live "+
				"checks would validate a different handler than the service runs",
				route, handler, harnessHandler)
		}
	}
	for route := range harness {
		if _, registered := server[route]; !registered {
			t.Errorf("the harness registers %s but the server does not", route)
		}
	}
	t.Logf("the harness and %s bind %d routes to the same handlers", routerFile, len(server))
}

// registrationHandlers maps "METHOD /path" to the handler expression each file registers.
func registrationHandlers(t *testing.T, path string) map[string]string {
	t.Helper()

	handlers := map[string]string{}
	for _, match := range registrationLine.FindAllStringSubmatch(string(readFile(t, path)), -1) {
		handlers[match[1]+" "+match[2]] = match[3]
	}
	return handlers
}

// loadContractDocument reads the published contract as a document.
//
// It is loaded through the file on disk rather than from a fixture so that every check here
// runs against the contract a consumer would download.
func loadContractDocument(t *testing.T) (*apicontract.Document, *apicontract.SchemaValidator) {
	t.Helper()

	document, err := apicontract.LoadDocumentFile(contractFile)
	if err != nil {
		t.Fatalf("the contract does not parse, so nothing can be validated against it: %v", err)
	}
	return document, apicontract.NewSchemaValidator(document)
}

// decodeJSON decodes a recorded body into target, failing with the body text when it is not
// JSON. Numbers are decoded as json.Number so an id above 2^53 is not silently rounded and
// then reported as a schema violation it never committed.
func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder, target any) {
	t.Helper()

	decoder := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		t.Fatalf("decode JSON response %q: %v", rec.Body.String(), err)
	}
}
