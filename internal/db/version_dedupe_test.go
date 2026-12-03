package db

import (
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// TestMigrate_CollapsesDuplicateVersionsKeepsChildren proves the migration that
// the live catalogue needed: duplicate (movie_id, file_path) rows are collapsed to
// the row that owns data, and no dependent rows are lost.
func TestMigrate_CollapsesDuplicateVersionsKeepsChildren(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "dedupe.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()

	// Build the schema WITHOUT the unique versions index so a duplicate can exist,
	// mirroring a database written by the older build.
	if _, err := database.Exec(Schema); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	// Insert the pair directly, bypassing InsertVersionTx's protections.
	res, err := database.Exec(
		`INSERT INTO movies (canonical_title, year, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		"Interrupted Film", 1982, now(), now())
	if err != nil {
		t.Fatalf("insert movie: %v", err)
	}
	movieID, _ := res.LastInsertId()

	const filePath = "/Филмови/Bomber (1982)/Bomber.mp4"
	insertVersion := func(status string) int64 {
		r, err := database.Exec(
			`INSERT INTO movie_versions (movie_id, endpoint_id, directory_path, file_path, remote_url,
				quality, fingerprint, processing_status, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			movieID, "synology-home", "/Филмови/Bomber (1982)", filePath,
			"smb://host/share/Bomber.mp4", "720p", "fp-same", status, now(), now())
		if err != nil {
			t.Fatalf("insert version %s: %v", status, err)
		}
		id, _ := r.LastInsertId()
		return id
	}
	pendingID := insertVersion("pending")
	completeID := insertVersion("complete")

	// Give the complete row children; the pending row stays empty (as in the wild).
	if _, err := database.Exec(
		`INSERT INTO video_streams (version_id, stream_index, stream_type, codec_name, created_at)
		 VALUES (?, 0, 'video', 'h264', ?)`, completeID, now()); err != nil {
		t.Fatalf("insert stream: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO assets (version_id, type, path, file_size, created_at)
		 VALUES (?, 'cover', '/tmp/c.jpg', 100, ?)`, completeID, now()); err != nil {
		t.Fatalf("insert asset: %v", err)
	}

	// Migrate must collapse the duplicate and create the unique index.
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	var remaining int
	if err := database.QueryRow(
		`SELECT COUNT(*) FROM movie_versions WHERE movie_id = ? AND file_path = ?`,
		movieID, filePath).Scan(&remaining); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("version rows for the file = %d, want 1 (duplicate not collapsed)", remaining)
	}

	var survivor int64
	if err := database.QueryRow(
		`SELECT id FROM movie_versions WHERE movie_id = ? AND file_path = ?`,
		movieID, filePath).Scan(&survivor); err != nil {
		t.Fatalf("get survivor: %v", err)
	}
	if survivor != completeID {
		t.Errorf("survivor = %d, want the complete row %d (the pending orphan should go)", survivor, completeID)
	}
	if survivor == pendingID {
		t.Error("the empty pending row was kept and the row owning data was deleted")
	}

	// Children must still be attached.
	var streams, assets int
	database.QueryRow(`SELECT COUNT(*) FROM video_streams WHERE version_id = ?`, survivor).Scan(&streams)
	database.QueryRow(`SELECT COUNT(*) FROM assets WHERE version_id = ?`, survivor).Scan(&assets)
	if streams != 1 {
		t.Errorf("streams on survivor = %d, want 1", streams)
	}
	if assets != 1 {
		t.Errorf("assets on survivor = %d, want 1", assets)
	}
}

// TestInsertVersion_RejectsDuplicateFilePath proves the unique index now prevents
// the duplicate at write time, so a future interrupted run cannot recreate it.
func TestInsertVersion_RejectsDuplicateFilePatch(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "unique.db"))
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
	movieID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Unique Film", Year: 2001})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	row := VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Unique",
		FilePath:         "/Филмови/Unique/movie.mkv",
		RemoteURL:        "smb://host/share/movie.mkv",
		Quality:          "1080p",
		Fingerprint:      "fp-1",
		ProcessingStatus: "complete",
	}
	if _, err := InsertVersionTx(tx, row); err != nil {
		t.Fatalf("first InsertVersionTx: %v", err)
	}
	row.Fingerprint = "fp-2"
	if _, err := InsertVersionTx(tx, row); err == nil {
		t.Error("a second version row for the same (movie_id, file_path) must be rejected")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
}

// TestDeleteVersionDataForFileTx_RemovesChildren proves the replace path used by
// the scanner cleans up dependent rows, so no foreign key is violated and no
// orphan is left behind. It seeds a single version with children (the unique index
// makes a duplicate pair impossible), then deletes by file path.
func TestDeleteVersionDataForFileTx_RemovesChildren(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "replace.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	const filePath = "/Филмови/Replace (2001)/movie.mkv"

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	movieID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Replace Film", Year: 2001})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	versionID, err := InsertVersionTx(tx, VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Replace (2001)",
		FilePath:         filePath,
		RemoteURL:        "smb://host/share/movie.mkv",
		Quality:          "1080p",
		Fingerprint:      "fp-replace",
		ProcessingStatus: "pending",
	})
	if err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}
	if err := InsertVideoStreamTx(tx, VideoStreamRow{
		VersionID: versionID, StreamIndex: 0, StreamType: "video", CodecName: "h264",
	}); err != nil {
		t.Fatalf("InsertVideoStreamTx: %v", err)
	}
	if err := InsertAssetTx(tx, versionID, "cover", "/tmp/cover.jpg", 10, 10, 100, "abc"); err != nil {
		t.Fatalf("InsertAssetTx: %v", err)
	}
	subID, err := InsertSubtitleTx(tx, versionID, movieID, "sr", "/tmp/x.srt", "srt")
	if err != nil {
		t.Fatalf("InsertSubtitleTx: %v", err)
	}
	if err := InsertSubtitleVersionMatchTx(tx, subID, versionID, 1.0, "filename_match"); err != nil {
		t.Fatalf("InsertSubtitleVersionMatchTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Now replace, exactly as phase 2 of a re-processing scan does.
	tx, err = database.Begin()
	if err != nil {
		t.Fatalf("Begin replace: %v", err)
	}
	removed, err := DeleteVersionDataForFileTx(tx, movieID, filePath)
	if err != nil {
		t.Fatalf("DeleteVersionDataForFileTx: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d version row(s), want 1", removed)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit replace: %v", err)
	}

	checks := []struct {
		name  string
		query string
	}{
		{"versions", `SELECT COUNT(*) FROM movie_versions WHERE id = ` + itoaDB(versionID)},
		{"streams", `SELECT COUNT(*) FROM video_streams WHERE version_id = ` + itoaDB(versionID)},
		{"assets", `SELECT COUNT(*) FROM assets WHERE version_id = ` + itoaDB(versionID)},
		{"subtitles", `SELECT COUNT(*) FROM subtitles WHERE version_id = ` + itoaDB(versionID)},
		{"subtitle matches", `SELECT COUNT(*) FROM subtitle_version_matches WHERE version_id = ` + itoaDB(versionID)},
	}
	for _, c := range checks {
		var n int
		if err := database.QueryRow(c.query).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", c.name, err)
		}
		if n != 0 {
			t.Errorf("%s remaining after replace = %d, want 0", c.name, n)
		}
	}
}

// itoaDB converts an int64 to string without pulling in strconv at call sites.
func itoaDB(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
