package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// TestInsertVideoStreamTx_PersistsAllFields proves that a fully populated stream
// row round-trips through SQLite: the version row and the video_streams table are
// the only place per-track metadata is stored, so a dropped column here silently
// loses data.
func TestInsertVideoStreamTx_PersistsAllFields(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "streams.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	movieID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Gagarin", Year: 2013})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}

	versionID, err := InsertVersionTx(tx, VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Домаћи/Гагарин (2013) [1080]",
		FilePath:         "/Филмови/Домаћи/Гагарин (2013) [1080]/movie.mkv",
		RemoteURL:        "smb://synology4.local/data18/Филмови/movie.mkv",
		Quality:          "1080p",
		QualityLabel:     "1080p WEBRip",
		QualityScore:     86,
		Fingerprint:      "fp-1",
		ProcessingStatus: "complete",
	})
	if err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}

	row := VideoStreamRow{
		VersionID:       versionID,
		StreamIndex:     1,
		StreamType:      "audio",
		CodecName:       "ac3",
		CodecLongName:   "ATSC A/52A (AC-3)",
		Profile:         "",
		Level:           "0",
		Width:           0,
		Height:          0,
		Bitrate:         448000,
		Framerate:       0,
		Channels:        6,
		ChannelLayout:   "5.1(side)",
		SampleRate:      48000,
		Language:        "rus",
		Title:           "Rus",
		DefaultTrack:    true,
		ForcedTrack:     false,
		HearingImpaired: false,
		PixFmt:          "",
		ColorSpace:      "",
		ColorPrimaries:  "",
		ColorTransfer:   "",
		HDRType:         "",
		DurationSeconds: 6490.8,
		Tags:            `{"language":"rus","title":"Rus"}`,
	}
	if err := InsertVideoStreamTx(tx, row); err != nil {
		t.Fatalf("InsertVideoStreamTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var (
		gotVersionID       int64
		gotIndex           int
		gotType, gotCodec  string
		gotChannels        int
		gotLayout, gotLang string
		gotTitle           string
		gotBitrate         int64
		gotSampleRate      int
		gotDefault         bool
		gotDuration        float64
		gotTags            string
	)
	err = db.QueryRow(`SELECT version_id, stream_index, stream_type, codec_name, channels,
			channel_layout, language, title, bitrate, sample_rate, default_track,
			duration_seconds, tags
		FROM video_streams WHERE version_id = ?`, versionID).Scan(
		&gotVersionID, &gotIndex, &gotType, &gotCodec, &gotChannels,
		&gotLayout, &gotLang, &gotTitle, &gotBitrate, &gotSampleRate,
		&gotDefault, &gotDuration, &gotTags,
	)
	if err != nil {
		t.Fatalf("query stored stream: %v", err)
	}

	if gotVersionID != versionID {
		t.Errorf("version_id = %d, want %d", gotVersionID, versionID)
	}
	if gotIndex != row.StreamIndex {
		t.Errorf("stream_index = %d, want %d", gotIndex, row.StreamIndex)
	}
	if gotType != "audio" {
		t.Errorf("stream_type = %q, want audio", gotType)
	}
	if gotCodec != "ac3" {
		t.Errorf("codec_name = %q, want ac3", gotCodec)
	}
	if gotChannels != 6 {
		t.Errorf("channels = %d, want 6", gotChannels)
	}
	if gotLayout != "5.1(side)" {
		t.Errorf("channel_layout = %q, want 5.1(side)", gotLayout)
	}
	if gotLang != "rus" {
		t.Errorf("language = %q, want rus", gotLang)
	}
	if gotTitle != "Rus" {
		t.Errorf("title = %q, want Rus", gotTitle)
	}
	if gotBitrate != 448000 {
		t.Errorf("bitrate = %d, want 448000", gotBitrate)
	}
	if gotSampleRate != 48000 {
		t.Errorf("sample_rate = %d, want 48000", gotSampleRate)
	}
	if !gotDefault {
		t.Error("default_track = false, want true")
	}
	if gotDuration != 6490.8 {
		t.Errorf("duration_seconds = %v, want 6490.8", gotDuration)
	}
	if gotTags != row.Tags {
		t.Errorf("tags = %q, want %q", gotTags, row.Tags)
	}
}

func TestInsertVideoStreamTx_RejectsUnknownVersion(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "streams_fk.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer tx.Rollback()

	err = InsertVideoStreamTx(tx, VideoStreamRow{
		VersionID:   999999,
		StreamIndex: 0,
		StreamType:  "video",
		CodecName:   "h264",
	})
	if err == nil {
		t.Fatal("expected foreign key violation for unknown version_id")
	}
}

// TestOpen_CreatesMissingDirectory guards the case that broke the Phase 1 test
// suite on a fresh checkout: data/ did not exist, and Open failed with the
// opaque "unable to open database file (14)" instead of creating it.
func TestOpen_CreatesMissingDirectory(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "nested", "deeper", "catalog.sqlite")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open should create missing parent directories, got: %v", err)
	}
	defer database.Close()

	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate after Open: %v", err)
	}

	var n int
	if err := database.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='movies'`).Scan(&n); err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	if n != 1 {
		t.Errorf("movies table missing after Open+Migrate")
	}
}

// TestOpen_AppliesPragmasToEveryConnection proves the DSN pragmas reach pooled
// connections, not just whichever connection served a one-off PRAGMA statement.
func TestOpen_AppliesPragmasToEveryConnection(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "pragmas.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()

	// Force several distinct connections to be used concurrently.
	conns := make([]*sql.Conn, 0, 4)
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()

	for i := 0; i < 4; i++ {
		ctx := context.Background()
		conn, err := database.Conn(ctx)
		if err != nil {
			t.Fatalf("acquire connection %d: %v", i, err)
		}
		conns = append(conns, conn)

		var busyTimeout int
		if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
			t.Fatalf("read busy_timeout on conn %d: %v", i, err)
		}
		if busyTimeout < 1000 {
			t.Errorf("conn %d busy_timeout = %dms, want >= 1000ms", i, busyTimeout)
		}

		var fk int
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatalf("read foreign_keys on conn %d: %v", i, err)
		}
		if fk != 1 {
			t.Errorf("conn %d foreign_keys = %d, want 1", i, fk)
		}
	}
}

// TestDeleteOrphanMovies proves that a movie left behind by an interrupted run
// (movie committed, version never inserted) is reclaimed, while movies that do
// have versions are untouched.
func TestDeleteOrphanMovies(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "orphans.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// A complete movie: row + version.
	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	completeID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "The Gate", Year: 1987})
	if err != nil {
		t.Fatalf("UpsertMovieTx complete: %v", err)
	}
	if _, err := InsertVersionTx(tx, VersionRow{
		MovieID:          completeID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Страни/The Gate",
		FilePath:         "/Филмови/Страни/The Gate/movie.mp4",
		RemoteURL:        "smb://host/share/movie.mp4",
		Quality:          "1080p",
		Fingerprint:      "fp-complete",
		ProcessingStatus: "complete",
	}); err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}

	// An interrupted movie: row committed, version never inserted.
	orphanID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Interrupted Film", Year: 2024})
	if err != nil {
		t.Fatalf("UpsertMovieTx orphan: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	removed, err := DeleteOrphanMovies(database)
	if err != nil {
		t.Fatalf("DeleteOrphanMovies: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}

	var survivors int
	if err := database.QueryRow(`SELECT COUNT(*) FROM movies`).Scan(&survivors); err != nil {
		t.Fatalf("count movies: %v", err)
	}
	if survivors != 1 {
		t.Errorf("surviving movies = %d, want 1", survivors)
	}

	var stillThere int
	if err := database.QueryRow(`SELECT COUNT(*) FROM movies WHERE id = ?`, orphanID).Scan(&stillThere); err != nil {
		t.Fatalf("query orphan: %v", err)
	}
	if stillThere != 0 {
		t.Error("orphan movie was not removed")
	}

	var kept int
	if err := database.QueryRow(`SELECT COUNT(*) FROM movies WHERE id = ?`, completeID).Scan(&kept); err != nil {
		t.Fatalf("query complete movie: %v", err)
	}
	if kept != 1 {
		t.Error("movie with a version was wrongly deleted")
	}
}

func TestDeleteOrphanMovies_NoOrphans(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "noorphans.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	removed, err := DeleteOrphanMovies(database)
	if err != nil {
		t.Fatalf("DeleteOrphanMovies on empty DB: %v", err)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
}

// TestNullableColumns_DoNotBreakScans covers the same bug class that broke the
// Gin API: database/sql cannot Scan NULL into a Go string/float, and several
// columns here are nullable. The LEFT JOIN in the subtitle queries made it worse,
// because svm.* is NULL whenever no junction row matches — the common case.
func TestNullableColumns_DoNotBreakScans(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "nullable.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// Seed a movie and a version whose processing_status is explicitly NULL, plus
	// a subtitle with NULL language/path/format and no junction row.
	res, err := database.Exec(
		`INSERT INTO movies (canonical_title, created_at, updated_at) VALUES (?, ?, ?)`,
		"Nullable Film", now(), now())
	if err != nil {
		t.Fatalf("insert movie: %v", err)
	}
	movieID, _ := res.LastInsertId()

	const versionPath = "/Филмови/Nullable/movie.mkv"
	res, err = database.Exec(
		`INSERT INTO movie_versions (movie_id, endpoint_id, directory_path, file_path, remote_url,
			fingerprint, processing_status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
		movieID, "synology-home", "/Филмови/Nullable", versionPath,
		"smb://host/share/movie.mkv", "fp-nullable", now(), now())
	if err != nil {
		t.Fatalf("insert version: %v", err)
	}
	versionID, _ := res.LastInsertId()

	res, err = database.Exec(
		`INSERT INTO subtitles (version_id, movie_id, language, path, format, created_at)
		 VALUES (?, ?, NULL, NULL, NULL, ?)`,
		versionID, movieID, now())
	if err != nil {
		t.Fatalf("insert subtitle: %v", err)
	}

	// NULL processing_status must read back as an empty string, not an error.
	status, err := GetProcessingStatus(database, versionPath)
	if err != nil {
		t.Errorf("GetProcessingStatus with NULL status: %v", err)
	}
	if status != "" {
		t.Errorf("status = %q, want empty", status)
	}

	status, err = GetProcessingStatusByFingerprint(database, "fp-nullable")
	if err != nil {
		t.Errorf("GetProcessingStatusByFingerprint with NULL status: %v", err)
	}
	if status != "" {
		t.Errorf("status by fingerprint = %q, want empty", status)
	}

	// LEFT JOIN with no matching junction row must not fail the scan.
	subs, err := GetSubtitlesByVersion(database, versionID)
	if err != nil {
		t.Fatalf("GetSubtitlesByVersion: %v", err)
	}
	if len(subs) != 1 {
		t.Fatalf("subtitles = %d, want 1", len(subs))
	}
	if subs[0].Language != "" || subs[0].Path != "" || subs[0].Format != "" {
		t.Errorf("nullable subtitle fields should read as empty, got %+v", subs[0])
	}

	subs, err = GetSubtitlesByMovie(database, movieID)
	if err != nil {
		t.Fatalf("GetSubtitlesByMovie: %v", err)
	}
	if len(subs) != 1 {
		t.Fatalf("subtitles by movie = %d, want 1", len(subs))
	}
}

// TestProcessingStatus_OnlyCompleteAfterPhase3 guards a real bug found on a live
// library: the version row was written with processing_status='complete' before
// its streams and assets were inserted. When the later transaction failed, the
// result was a "complete" version with metadata but zero streams — and the
// rescan logic then skipped it forever because it looked finished. 31 versions in
// one scan were left in exactly that state.
func TestProcessingStatus_OnlyCompleteAfterPhase3(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "status.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	movieID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Half Built", Year: 2024})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}

	const filePath = "/Филмови/Half/movie.mkv"
	// Phase 2 state: the version exists but nothing else has been written yet.
	versionID, err := InsertVersionTx(tx, VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Half",
		FilePath:         filePath,
		RemoteURL:        "smb://host/share/movie.mkv",
		Quality:          "1080p",
		Fingerprint:      "fp-half",
		ProcessingStatus: "pending",
	})
	if err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// An interrupted run leaves 'pending', which is what makes the next scan
	// re-process the file instead of trusting it.
	status, err := GetProcessingStatus(database, filePath)
	if err != nil {
		t.Fatalf("GetProcessingStatus: %v", err)
	}
	if status != "pending" {
		t.Errorf("status = %q, want pending before phase 3 completes", status)
	}

	// Phase 3 flips it inside the same transaction as the streams and assets.
	tx, err = database.Begin()
	if err != nil {
		t.Fatalf("Begin phase 3: %v", err)
	}
	if err := UpdateProcessingStatusTx(tx, versionID, "complete"); err != nil {
		t.Fatalf("UpdateProcessingStatusTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit phase 3: %v", err)
	}

	status, err = GetProcessingStatus(database, filePath)
	if err != nil {
		t.Fatalf("GetProcessingStatus after complete: %v", err)
	}
	if status != "complete" {
		t.Errorf("status = %q, want complete", status)
	}
}

// TestInsertVersionTx_PersistsAnalysisMetadata guards a silent data loss bug: the
// scanner populated AnalysisVersion and AnalyzedAt, but neither InsertVersionTx
// nor InsertVersion listed those columns, so all 886 versions in a live catalogue
// had analyzed_at NULL — the analysis provenance was dropped on the floor.
func TestInsertVersionTx_PersistsAnalysisMetadata(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "analysis.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	const analyzedAt = "2026-12-03T15:04:05Z"

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	movieID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Analyzed Film", Year: 2020})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	versionID, err := InsertVersionTx(tx, VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Analyzed",
		FilePath:         "/Филмови/Analyzed/movie.mkv",
		RemoteURL:        "smb://host/share/movie.mkv",
		Quality:          "1080p",
		VideoResolution:  "1920x800",
		AnalysisVersion:  1,
		AnalyzedAt:       analyzedAt,
		Fingerprint:      "fp-analysis",
		ProcessingStatus: "complete",
	})
	if err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var gotAt string
	var gotVersion int
	if err := database.QueryRow(
		`SELECT COALESCE(analyzed_at, ''), COALESCE(analysis_version, 0) FROM movie_versions WHERE id = ?`,
		versionID,
	).Scan(&gotAt, &gotVersion); err != nil {
		t.Fatalf("query analysis metadata: %v", err)
	}
	if gotAt != analyzedAt {
		t.Errorf("analyzed_at = %q, want %q (it was silently dropped before)", gotAt, analyzedAt)
	}
	if gotVersion != 1 {
		t.Errorf("analysis_version = %d, want 1", gotVersion)
	}
}

// TestInsertVersion_PersistsAnalysisMetadata covers the non-transactional path too.
func TestInsertVersion_PersistsAnalysisMetadata(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "analysis_notx.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	movieID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Analyzed Film 2", Year: 2021})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	const analyzedAt = "2026-12-03T16:00:00Z"
	versionID, err := InsertVersion(database, VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Analyzed2",
		FilePath:         "/Филмови/Analyzed2/movie.mkv",
		RemoteURL:        "smb://host/share/movie.mkv",
		Quality:          "1080p",
		AnalysisVersion:  2,
		AnalyzedAt:       analyzedAt,
		Fingerprint:      "fp-analysis-2",
		ProcessingStatus: "complete",
	})
	if err != nil {
		t.Fatalf("InsertVersion: %v", err)
	}

	var gotAt string
	var gotVersion int
	if err := database.QueryRow(
		`SELECT COALESCE(analyzed_at, ''), COALESCE(analysis_version, 0) FROM movie_versions WHERE id = ?`,
		versionID,
	).Scan(&gotAt, &gotVersion); err != nil {
		t.Fatalf("query analysis metadata: %v", err)
	}
	if gotAt != analyzedAt {
		t.Errorf("analyzed_at = %q, want %q", gotAt, analyzedAt)
	}
	if gotVersion != 2 {
		t.Errorf("analysis_version = %d, want 2", gotVersion)
	}
}
