package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-catalog/internal/analyzer"
	"llm-catalog/internal/assets"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/metadata"

	_ "modernc.org/sqlite"
)

func TestAudioTracksJSON_Empty(t *testing.T) {
	if got := audioTracksJSON(nil); got != "" {
		t.Errorf("audioTracksJSON(nil) = %q, want empty string", got)
	}
}

func TestAudioTracksJSON_SerialisesTracks(t *testing.T) {
	streams := []analyzer.StreamInfo{
		{
			Index:         1,
			CodecName:     "ac3",
			Channels:      6,
			ChannelLayout: "5.1(side)",
			SampleRate:    48000,
			Bitrate:       448000,
			Language:      "rus",
			Title:         "Rus",
			DefaultTrack:  true,
		},
		{
			Index:     2,
			CodecName: "aac",
			Channels:  2,
		},
	}

	encoded := audioTracksJSON(streams)
	if encoded == "" {
		t.Fatal("expected JSON output")
	}

	var decoded []map[string]any
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v (%s)", err, encoded)
	}
	if len(decoded) != 2 {
		t.Fatalf("track count = %d, want 2", len(decoded))
	}
	if decoded[0]["codec"] != "ac3" {
		t.Errorf("first codec = %v, want ac3", decoded[0]["codec"])
	}
	if decoded[0]["language"] != "rus" {
		t.Errorf("first language = %v, want rus", decoded[0]["language"])
	}
	if decoded[0]["default"] != true {
		t.Errorf("first default = %v, want true", decoded[0]["default"])
	}
	// Unknown language must never be stored as an empty value.
	if decoded[1]["language"] != "und" {
		t.Errorf("second language = %v, want und", decoded[1]["language"])
	}
}

func TestSubtitleTracksJSON(t *testing.T) {
	if got := subtitleTracksJSON(nil); got != "" {
		t.Errorf("subtitleTracksJSON(nil) = %q, want empty string", got)
	}

	streams := []analyzer.StreamInfo{
		{Index: 3, CodecName: "subrip", Language: "srp", ForcedTrack: true},
		{Index: 4, CodecName: "hdmv_pgs_subtitle"},
	}
	encoded := subtitleTracksJSON(streams)
	var decoded []map[string]any
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if len(decoded) != 2 {
		t.Fatalf("subtitle track count = %d, want 2", len(decoded))
	}
	if decoded[0]["forced"] != true {
		t.Errorf("first forced = %v, want true", decoded[0]["forced"])
	}
	if decoded[1]["language"] != "und" {
		t.Errorf("second language = %v, want und", decoded[1]["language"])
	}
}

// TestInsertStreamsTx_WritesEveryStream proves the analysed streams actually land
// in the video_streams table for the version being catalogued.
func TestInsertStreamsTx_WritesEveryStream(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "scanner.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	movieID, err := db.UpsertMovieTx(tx, db.MovieRow{CanonicalTitle: "Gagarin", Year: 2013})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	versionID, err := db.InsertVersionTx(tx, db.VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Домаћи/Гагарин (2013) [1080]",
		FilePath:         "/Филмови/Домаћи/Гагарин (2013) [1080]/movie.mkv",
		RemoteURL:        "smb://synology4.local/data18/Филмови/movie.mkv",
		Quality:          "1080p",
		Fingerprint:      "fp-streams",
		ProcessingStatus: "complete",
	})
	if err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}

	analysis := &analyzer.VideoAnalysis{
		VideoStream: &analyzer.StreamInfo{
			Index: 0, CodecName: "h264", CodecLongName: "H.264", Width: 1920, Height: 1080,
			Framerate: 25, PixFmt: "yuv420p", ColorSpace: "bt709",
		},
		AudioStreams: []analyzer.StreamInfo{
			{Index: 1, CodecName: "ac3", Channels: 6, ChannelLayout: "5.1(side)", Language: "rus"},
		},
		SubtitleStreams: []analyzer.StreamInfo{
			{Index: 2, CodecName: "subrip", Language: "eng"},
		},
	}

	if err := insertStreamsTx(tx, versionID, analysis); err != nil {
		t.Fatalf("insertStreamsTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var total int
	if err := database.QueryRow(`SELECT COUNT(*) FROM video_streams WHERE version_id = ?`, versionID).Scan(&total); err != nil {
		t.Fatalf("count streams: %v", err)
	}
	if total != 3 {
		t.Fatalf("stream rows = %d, want 3 (1 video + 1 audio + 1 subtitle)", total)
	}

	for streamType, wantCodec := range map[string]string{
		"video": "h264", "audio": "ac3", "subtitle": "subrip",
	} {
		var codec string
		err := database.QueryRow(`SELECT codec_name FROM video_streams WHERE version_id = ? AND stream_type = ?`,
			versionID, streamType).Scan(&codec)
		if err != nil {
			t.Errorf("query %s stream: %v", streamType, err)
			continue
		}
		if codec != wantCodec {
			t.Errorf("%s codec = %q, want %q", streamType, codec, wantCodec)
		}
	}
}

// TestInsertAssetsTx_UsesVersionID is the regression test for a bug where the
// scanner passed a *movie* ID into the assets.version_id column. Because that
// column is `NOT NULL REFERENCES movie_versions(id)` and foreign keys are
// enforced, every asset insert failed and the assets table stayed empty even
// though covers had been downloaded successfully.
func TestInsertAssetsTx_UsesVersionID(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "assets.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	movieID, err := db.UpsertMovieTx(tx, db.MovieRow{CanonicalTitle: "Gagarin", Year: 2013})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	// Give the movie a second version so the version ID genuinely differs from the
	// movie ID, which is the situation the bug depended on.
	makeVersion := func(fingerprint, filePath string) int64 {
		id, err := db.InsertVersionTx(tx, db.VersionRow{
			MovieID:          movieID,
			EndpointID:       "synology-home",
			DirectoryPath:    "/Филмови/Домаћи/Гагарин (2013) [1080]",
			FilePath:         filePath,
			RemoteURL:        "smb://synology4.local/data18/Филмови/movie.mkv",
			Quality:          "1080p",
			Fingerprint:      fingerprint,
			ProcessingStatus: "complete",
		})
		if err != nil {
			t.Fatalf("InsertVersionTx: %v", err)
		}
		return id
	}
	makeVersion("fp-assets-first", "/Филмови/Домаћи/Гагарин (2013) [1080]/movie.mkv")
	versionID := makeVersion("fp-assets-second", "/Филмови/Домаћи/Гагарин (2013) [1080]/movie.cd2.mkv")

	// The movie ID and version ID are different values in a real scan; using the
	// movie ID here is exactly what used to break.
	if movieID == versionID {
		t.Fatalf("test premise broken: movieID and versionID are both %d", movieID)
	}

	// Real files: insertAssetsTx measures each asset on disk (dimensions, byte
	// size, SHA256), so the fixture must contain genuine images.
	assetDir := t.TempDir()
	writeJPEG := func(name string, w, h int) string {
		path := filepath.Join(assetDir, name)
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for x := 0; x < w; x++ {
			for y := 0; y < h; y++ {
				img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
			}
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if err := jpeg.Encode(f, img, nil); err != nil {
			f.Close()
			t.Fatalf("encode %s: %v", name, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close %s: %v", name, err)
		}
		return path
	}

	coverPath := writeJPEG("cover_1.jpg", 40, 60)
	thumbLow := writeJPEG("1_low.jpg", 8, 12)
	thumbHigh := writeJPEG("1_high.jpg", 16, 24)
	frameA := writeJPEG("1_a.jpg", 32, 18)
	frameB := writeJPEG("1_b.jpg", 32, 18)

	err = insertAssetsTx(tx, versionID, coverPath, thumbLow, thumbHigh, []string{frameA, frameB})
	if err != nil {
		t.Fatalf("insertAssetsTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var total int
	if err := database.QueryRow(`SELECT COUNT(*) FROM assets WHERE version_id = ?`, versionID).Scan(&total); err != nil {
		t.Fatalf("count assets: %v", err)
	}
	if total != 5 {
		t.Fatalf("asset rows = %d, want 5 (cover + 2 thumbnails + 2 frames)", total)
	}

	// No asset row may be attributed to the movie ID misfiled as a version ID.
	var misfiled int
	if err := database.QueryRow(`SELECT COUNT(*) FROM assets WHERE version_id = ?`, movieID).Scan(&misfiled); err != nil {
		t.Fatalf("count misfiled assets: %v", err)
	}
	if misfiled != 0 {
		t.Errorf("found %d asset rows filed under the movie ID %d", misfiled, movieID)
	}

	for typ, want := range map[string]int{"cover": 1, "thumbnail_low": 1, "thumbnail_high": 1, "frame": 2} {
		var n int
		if err := database.QueryRow(`SELECT COUNT(*) FROM assets WHERE version_id = ? AND type = ?`, versionID, typ).Scan(&n); err != nil {
			t.Errorf("count %s: %v", typ, err)
			continue
		}
		if n != want {
			t.Errorf("%s assets = %d, want %d", typ, n, want)
		}
	}
}

func TestInsertAssetsTx_NoAssets(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "noassets.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer tx.Rollback()

	if err := insertAssetsTx(tx, 1, "", "", "", nil); err != nil {
		t.Fatalf("insertAssetsTx with no assets should be a no-op, got: %v", err)
	}
}

// TestMovieRowFromMovie_MapsEveryField guards against the bug where only nine
// fields were copied, silently dropping poster paths, genres, cast, crew,
// keywords, tagline, runtime, certification and enrichment status.
func TestMovieRowFromMovie_MapsEveryField(t *testing.T) {
	movie := &metadata.Movie{
		TMDBID:              199327,
		IMDBID:              "tt28592007",
		CanonicalTitle:      "Gagarin: First in Space",
		OriginalTitle:       "Гагарин. Первый в космосе",
		AlternativeTitles:   []string{"Gagarin", "First in Space"},
		Year:                2013,
		Runtime:             108,
		Rating:              "PG-13",
		Plot:                "The first manned space flight.",
		Tagline:             "He was first.",
		Language:            "ru",
		OriginCountry:       []string{"RU"},
		Genres:              []string{"Drama", "History"},
		Keywords:            []string{"space", "cosmonaut"},
		ScoreIMDB:           6.6,
		ScoreTMDb:           6.9,
		ScoreMetacritic:     55,
		ScoreRottenTomatoes: 42,
		Cast:                []metadata.CastMember{{Name: "Yuri Baturin", Character: "Himself"}},
		Crew:                []metadata.CrewMember{{Name: "Pavel Parkhomenko", Job: "Director"}},
		Actors:              "Yuri Baturin",
		PosterPath:          "/poster.jpg",
		BackdropPath:        "/backdrop.jpg",
		LogoPath:            "/logo.png",
		ClearartPath:        "/clearart.png",
		DiscartPath:         "/discart.png",
		Certifications:      map[string]string{"US": "PG-13", "RU": "12+"},
		WatchProviders:      map[string][]string{"US": {"Netflix"}},
		EnrichmentSources:   []string{"tmdb", "omdb"},
		SubtitleLanguages:   []string{"sr", "en"},
		Quality:             "1080p",
	}

	row := movieRowFromMovie(movie)

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"CanonicalTitle", row.CanonicalTitle, movie.CanonicalTitle},
		{"OriginalTitle", row.OriginalTitle, movie.OriginalTitle},
		{"TMDBID", row.TMDBID, movie.TMDBID},
		{"IMDBID", row.IMDBID, movie.IMDBID},
		{"Year", row.Year, movie.Year},
		{"Runtime", row.Runtime, movie.Runtime},
		{"Certification", row.Certification, "PG-13"},
		{"Plot", row.Plot, movie.Plot},
		{"Tagline", row.Tagline, movie.Tagline},
		{"Language", row.Language, movie.Language},
		{"Actors", row.Actors, movie.Actors},
		{"PosterPath", row.PosterPath, movie.PosterPath},
		{"BackdropPath", row.BackdropPath, movie.BackdropPath},
		{"LogoPath", row.LogoPath, movie.LogoPath},
		{"ClearartPath", row.ClearartPath, movie.ClearartPath},
		{"DiscartPath", row.DiscartPath, movie.DiscartPath},
		{"ScoreIMDB", row.ScoreIMDB, movie.ScoreIMDB},
		{"ScoreTMDb", row.ScoreTMDb, movie.ScoreTMDb},
		{"ScoreMetacritic", row.ScoreMetacritic, movie.ScoreMetacritic},
		{"ScoreRottenTomatoes", row.ScoreRottenTomatoes, movie.ScoreRottenTomatoes},
		{"EnrichmentStatus", row.EnrichmentStatus, "complete"},
		{"EnrichmentVersion", row.EnrichmentVersion, 1},
		{"Quality", row.Quality, movie.Quality},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}

	// JSON columns must be real JSON, not the empty string.
	jsonColumns := map[string]string{
		"genres":             row.Genres,
		"keywords":           row.Keywords,
		"cast":               row.Cast,
		"crew":               row.Crew,
		"alternative_titles": row.AlternativeTitles,
		"origin_country":     row.OriginCountry,
		"watch_providers":    row.WatchProviders,
		"enrichment_sources": row.EnrichmentSources,
		"subtitle_languages": row.SubtitleLanguages,
	}
	for name, raw := range jsonColumns {
		if raw == "" {
			t.Errorf("%s column is empty, want JSON", name)
			continue
		}
		var decoded any
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Errorf("%s is not valid JSON: %v (%s)", name, err, raw)
		}
	}

	if row.Genres != `["Drama","History"]` {
		t.Errorf("genres = %s, want [\"Drama\",\"History\"]", row.Genres)
	}
}

func TestMovieRowFromMovie_NoTMDBIsPartial(t *testing.T) {
	row := movieRowFromMovie(&metadata.Movie{CanonicalTitle: "Unknown Film", Year: 1999})
	if row.EnrichmentStatus != "partial" {
		t.Errorf("EnrichmentStatus = %q, want partial when no TMDB id", row.EnrichmentStatus)
	}
	if row.LastEnrichedAt == "" {
		t.Error("LastEnrichedAt should be populated")
	}
	if row.Genres != "" {
		t.Errorf("empty genres should stay empty (NULL), got %q", row.Genres)
	}
}

// ---------------------------------------------------------------------------
// runWorkerPool dispatch tests
//
// These exercise the bounded producer/consumer machinery directly, with no SMB
// involvement, so they can prove exactly-once delivery, bounded concurrency,
// per-item error isolation, and leak-free cancellation under -race.
// ---------------------------------------------------------------------------

// TestRunWorkerPoolProcessesEveryItemExactlyOnce drives the pool with several
// hundred synthetic items and asserts each one is consumed exactly once while
// never exceeding the configured worker count.
func TestRunWorkerPoolProcessesEveryItemExactlyOnce(t *testing.T) {
	const (
		itemCount = 500
		workers   = 4
	)

	var (
		mu       sync.Mutex
		seen     = make(map[int]int, itemCount)
		inFlight atomic.Int64
		highMark atomic.Int64
	)

	produce := func(ctx context.Context, out chan<- int) error {
		for i := 0; i < itemCount; i++ {
			select {
			case out <- i:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	consume := func(ctx context.Context, item int) error {
		current := inFlight.Add(1)
		for {
			peak := highMark.Load()
			if current <= peak || highMark.CompareAndSwap(peak, current) {
				break
			}
		}
		defer inFlight.Add(-1)

		// Hold the slot briefly so concurrent workers genuinely overlap.
		time.Sleep(time.Millisecond)

		mu.Lock()
		seen[item]++
		mu.Unlock()
		return nil
	}

	if err := runWorkerPool(context.Background(), workers, produce, consume); err != nil {
		t.Fatalf("runWorkerPool returned error: %v", err)
	}

	if len(seen) != itemCount {
		t.Fatalf("processed %d distinct items, want %d", len(seen), itemCount)
	}
	for item := 0; item < itemCount; item++ {
		if got := seen[item]; got != 1 {
			t.Errorf("item %d processed %d times, want exactly once", item, got)
		}
	}

	if peak := highMark.Load(); peak > int64(workers) {
		t.Errorf("observed %d concurrent workers, want at most %d", peak, workers)
	}
}

// TestRunWorkerPoolBoundedConcurrencySingleWorker confirms the floor case: with
// one worker the high-water mark never exceeds one.
func TestRunWorkerPoolBoundedConcurrencySingleWorker(t *testing.T) {
	const itemCount = 50

	var (
		inFlight atomic.Int64
		highMark atomic.Int64
	)

	produce := func(ctx context.Context, out chan<- int) error {
		for i := 0; i < itemCount; i++ {
			select {
			case out <- i:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	consume := func(ctx context.Context, item int) error {
		current := inFlight.Add(1)
		for {
			peak := highMark.Load()
			if current <= peak || highMark.CompareAndSwap(peak, current) {
				break
			}
		}
		defer inFlight.Add(-1)
		time.Sleep(time.Millisecond)
		return nil
	}

	if err := runWorkerPool(context.Background(), 1, produce, consume); err != nil {
		t.Fatalf("runWorkerPool returned error: %v", err)
	}
	if peak := highMark.Load(); peak > 1 {
		t.Errorf("observed %d concurrent workers with workers=1", peak)
	}
}

// TestRunWorkerPoolItemErrorsDoNotAbortOthers proves one failing item neither
// stops the remaining work nor loses the error.
func TestRunWorkerPoolItemErrorsDoNotAbortOthers(t *testing.T) {
	const itemCount = 100

	var (
		mu        sync.Mutex
		processed []int
	)

	produce := func(ctx context.Context, out chan<- int) error {
		for i := 0; i < itemCount; i++ {
			select {
			case out <- i:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	consume := func(ctx context.Context, item int) error {
		mu.Lock()
		processed = append(processed, item)
		mu.Unlock()
		if item%7 == 0 {
			return errors.New("synthetic per-item failure")
		}
		return nil
	}

	err := runWorkerPool(context.Background(), 4, produce, consume)
	if err == nil {
		t.Fatal("expected an error from the failing items, got nil")
	}
	mu.Lock()
	count := len(processed)
	mu.Unlock()
	if count != itemCount {
		t.Errorf("processed %d items, want all %d despite per-item errors", count, itemCount)
	}
}

// TestRunWorkerPoolProducerErrorIsReturned confirms a producer failure surfaces
// after the already-queued items are drained.
func TestRunWorkerPoolProducerErrorIsReturned(t *testing.T) {
	producerErr := errors.New("listing failed")

	produce := func(ctx context.Context, out chan<- int) error {
		out <- 1
		out <- 2
		return producerErr
	}
	consume := func(ctx context.Context, item int) error { return nil }

	err := runWorkerPool(context.Background(), 2, produce, consume)
	if !errors.Is(err, producerErr) {
		t.Fatalf("got %v, want %v", err, producerErr)
	}
}

// TestRunWorkerPoolCancellationReturnsPromptlyAndLeaksNoGoroutines confirms a
// cancelled run stops quickly, leaves no goroutines behind, and does not block
// a producer mid-send.
func TestRunWorkerPoolCancellationReturnsPromptlyAndLeaksNoGoroutines(t *testing.T) {
	baseline := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var handled atomic.Int64
	produce := func(ctx context.Context, out chan<- int) error {
		for i := 0; ; i++ {
			select {
			case out <- i:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	consume := func(ctx context.Context, item int) error {
		if handled.Add(1) == 20 {
			cancel()
		}
		return nil
	}

	done := make(chan error, 1)
	go func() {
		done <- runWorkerPool(ctx, 4, produce, consume)
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runWorkerPool did not return within 5s of cancellation")
	}

	// Allow cancelled goroutines a brief settle window before comparing counts.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if runtime.NumGoroutine() <= baseline {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak: %d goroutines, baseline was %d",
				runtime.NumGoroutine(), baseline)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestScanWorkerCountHonoursConfigConfigAndDefault verifies the worker-count
// resolution rules: explicit config wins, otherwise the capped default.
func TestScanWorkerCountHonoursConfigConfigAndDefault(t *testing.T) {
	s := &Scanner{cfg: &config.Config{}}
	if got := s.scanWorkerCount(); got != min(runtime.NumCPU(), defaultMaxWorkers) {
		t.Errorf("default worker count = %d, want min(NumCPU, %d)", got, defaultMaxWorkers)
	}

	s.cfg.Scanner.WorkerCount = 17
	if got := s.scanWorkerCount(); got != 17 {
		t.Errorf("explicit worker count = %d, want 17", got)
	}
}

// TestListingWorkerCountHonoursEndpoint verifies max_concurrent_listings
// resolution, falling back to the default when the endpoint omits it.
func TestListingWorkerCountHonoursEndpoint(t *testing.T) {
	s := &Scanner{cfg: &config.Config{}}

	if got := s.listingWorkerCount(config.Endpoint{}); got != defaultMaxListings {
		t.Errorf("default listing count = %d, want %d", got, defaultMaxListings)
	}
	if got := s.listingWorkerCount(config.Endpoint{MaxConcurrentListings: 3}); got != 3 {
		t.Errorf("endpoint listing count = %d, want 3", got)
	}
}

// TestScanSkipsDisabledEndpointKeepsItsRows pins the operator contract that
// disabling an endpoint is a catalogue no-op: Scan must not dial it and must not
// delete the movies/versions it contributed in an earlier run. Verified end to
// end against a live SMB share (a disabled endpoint logs "endpoint disabled,
// skipping" and every row survives); this test pins the same behaviour without
// a network by pointing the disabled endpoint at a port that always refuses.
func TestScanSkipsDisabledEndpointKeepsItsRows(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(filepath.Join(dir, "scanner.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// Seed the row set owned by the endpoint that is about to be disabled.
	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	movieID, err := db.UpsertMovieTx(tx, db.MovieRow{CanonicalTitle: "Copper Lullaby", Year: 2020})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	if _, err := db.InsertVersionTx(tx, db.VersionRow{
		MovieID:          movieID,
		EndpointID:       "disabled-ep",
		DirectoryPath:    "/cliws/Beta",
		FilePath:         "/cliws/Beta/Copper Lullaby (2020) 1080p.mkv",
		RemoteURL:        "smb://127.0.0.1:1/media/cliws/Beta/Copper Lullaby (2020) 1080p.mkv",
		Fingerprint:      "fp-disabled-endpoint",
		ProcessingStatus: "complete",
	}); err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	assetsCfg := config.Assets{
		Root:            filepath.Join(dir, "assets"),
		CoversDir:       "covers",
		ThumbnailsDir:   "thumbnails",
		FramesDir:       "frames",
		ThumbnailFormat: "jpg",
	}
	cfg := &config.Config{
		Assets: assetsCfg,
		Scanner: config.Scanner{
			WorkerCount:        2,
			RootDivisionDepth:  1,
			VideoExtensions:    []string{".mkv"},
			SubtitleExtensions: []string{".srt"},
		},
		// Port 1 refuses immediately, so a dial would surface as an error
		// rather than a hang; a nil return proves the endpoint was skipped.
		Endpoints: []config.Endpoint{{
			ID:                "disabled-ep",
			Type:              "smb",
			Root:              "smb://127.0.0.1:1/media/cliws/Beta",
			Enabled:           false,
			RetryCount:        1,
			RetryDelaySeconds: 1,
		}},
	}

	s := New(cfg, database, nil, nil, assets.NewManager(assetsCfg))
	if err := s.Scan(false); err != nil {
		t.Fatalf("Scan with a disabled endpoint must not fail, got: %v", err)
	}

	var movies, versions int
	if err := database.QueryRow(`SELECT COUNT(*) FROM movies`).Scan(&movies); err != nil {
		t.Fatalf("count movies: %v", err)
	}
	if err := database.QueryRow(`SELECT COUNT(*) FROM movie_versions WHERE endpoint_id = ?`, "disabled-ep").Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if movies != 1 || versions != 1 {
		t.Fatalf("rows after skipping a disabled endpoint = %d movies / %d versions, want 1/1 (disabling must not delete rows)", movies, versions)
	}
}

// TestDedupePathsRemovesDuplicatesKeepsOrder guards the exactly-once property at
// the root level: overlapping division roots must not both walk the same dir.
func TestDedupePathsRemovesDuplicatesKeepsOrder(t *testing.T) {
	got := dedupePaths([]string{"/a", "/b", "/a", "/c", "/b"})
	want := []string{"/a", "/b", "/c"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
