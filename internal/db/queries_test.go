package db

import (
	"fmt"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// TestMigrate_CreateNewSchema tests that Migrate creates all expected tables.
func TestMigrate_CreateNewSchema(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	expectedTables := []string{
		"movies", "movie_versions", "subtitles", "assets",
		"subtitle_version_matches", "scan_state", "scan_logs", "video_streams",
	}
	for _, table := range expectedTables {
		var count int
		err := db.QueryRow(
			"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?",
			table,
		).Scan(&count)
		if err != nil {
			t.Errorf("query table %s returned error: %v", table, err)
			continue
		}
		if count == 0 {
			t.Errorf("expected table %s to exist", table)
		}
	}
}

// TestMigrate_Idempotent tests that running Migrate twice doesn't fail.
func TestMigrate_Idempotent(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("first Migrate returned error: %v", err)
	}
	if err := Migrate(db); err != nil {
		t.Fatalf("second Migrate returned error: %v", err)
	}
}

// TestUpsertMovieTx_Insert tests inserting a new movie within a transaction.
func TestUpsertMovieTx_Insert(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin returned error: %v", err)
	}

	movieRow := MovieRow{
		CanonicalTitle:      "Test Movie",
		Year:                2023,
		TMDBID:              12345,
		IMDBID:              "tt1234567",
		Plot:                "A test movie plot.",
		Language:            "en",
		Actors:              "Actor One, Actor Two",
		ScoreIMDB:           7.5,
		ScoreRottenTomatoes: 75,
		ScoreMetacritic:     65,
		Runtime:             120,
		TotalVersions:       1,
	}

	id, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("UpsertMovieTx returned error: %v", err)
	}
	if id == 0 {
		t.Fatal("expected non-zero ID")
	}

	tx.Commit()

	var title string
	err = db.QueryRow("SELECT canonical_title FROM movies WHERE id = ?", id).Scan(&title)
	if err != nil {
		t.Fatalf("Query returned error: %v", err)
	}
	if title != "Test Movie" {
		t.Errorf("expected title 'Test Movie', got %q", title)
	}
}

// TestUpsertMovieTx_Update tests updating an existing movie within a transaction.
func TestUpsertMovieTx_Update(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	movieRow := MovieRow{
		CanonicalTitle:      "Test Movie",
		Year:                2023,
		TMDBID:              12345,
		IMDBID:              "tt1234567",
		Plot:                "Original plot.",
		Language:            "en",
		Actors:              "Actor One",
		ScoreIMDB:           7.0,
		ScoreRottenTomatoes: 70,
		Runtime:             100,
		TotalVersions:       1,
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin returned error: %v", err)
	}

	id, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("first UpsertMovieTx returned error: %v", err)
	}

	movieRow.Plot = "Updated plot."
	movieRow.ScoreIMDB = 8.0
	movieRow.Actors = "Actor One, Actor Two"

	id2, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("second UpsertMovieTx returned error: %v", err)
	}
	if id != id2 {
		t.Errorf("expected same ID %d, got %d", id, id2)
	}

	tx.Commit()

	var plot string
	err = db.QueryRow("SELECT plot FROM movies WHERE id = ?", id).Scan(&plot)
	if err != nil {
		t.Fatalf("Query returned error: %v", err)
	}
	if plot != "Updated plot." {
		t.Errorf("expected plot 'Updated plot.', got %q", plot)
	}

	var score float64
	err = db.QueryRow("SELECT score_imdb FROM movies WHERE id = ?", id).Scan(&score)
	if err != nil {
		t.Fatalf("Query returned error: %v", err)
	}
	if score != 8.0 {
		t.Errorf("expected score_imdb 8.0, got %f", score)
	}
}

// TestVersionRow_InsertAndSelect tests inserting and reading a version row.
func TestVersionRow_InsertAndSelect(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	movieRow := MovieRow{
		CanonicalTitle: "Test Movie",
		Year:           2023,
		TMDBID:         12345,
		IMDBID:         "tt1234567",
		Plot:           "A test movie.",
		Language:       "en",
		Actors:         "Actor One",
		ScoreIMDB:      7.5,
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin returned error: %v", err)
	}

	movieID, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("UpsertMovieTx returned error: %v", err)
	}

	versionRow := VersionRow{
		MovieID:           movieID,
		EndpointID:        "endpoint-a",
		DirectoryPath:     "/Видео/Отечественные/The Gate (2023)",
		FilePath:          "/Видео/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		RemoteURL:         "smb://nas-a.example/<share>/<movies-dir>/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		Quality:           "1080p",
		QualityLabel:      "1080p WEB-DL",
		QualityScore:      85,
		SubtitleLanguages: "en",
		CoverPath:         "/assets/covers/cover_6917.jpg",
		Fingerprint:       "abc123def456",
	}

	versionID, err := InsertVersionTx(tx, versionRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("InsertVersionTx returned error: %v", err)
	}
	if versionID == 0 {
		t.Fatal("expected non-zero version ID")
	}

	tx.Commit()

	var dirPath string
	err = db.QueryRow("SELECT directory_path FROM movie_versions WHERE id = ?", versionID).Scan(&dirPath)
	if err != nil {
		t.Fatalf("Query returned error: %v", err)
	}
	if dirPath != "/Видео/Отечественные/The Gate (2023)" {
		t.Errorf("expected directory path '/Видео/Отечественные/The Gate (2023)', got %q", dirPath)
	}
}

// TestGetProcessingStatus tests getting processing status.
func TestGetProcessingStatus(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	movieRow := MovieRow{
		CanonicalTitle: "Test Movie",
		Year:           2023,
		TMDBID:         12345,
		IMDBID:         "tt1234567",
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin returned error: %v", err)
	}

	movieID, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("UpsertMovieTx returned error: %v", err)
	}

	versionRow := VersionRow{
		MovieID:          movieID,
		EndpointID:       "endpoint-a",
		DirectoryPath:    "/Видео/Отечественные/The Gate (2023)",
		FilePath:         "/Видео/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		RemoteURL:        "smb://nas-a.example/<share>/<movies-dir>/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		Quality:          "1080p",
		QualityLabel:     "1080p WEB-DL",
		QualityScore:     85,
		Fingerprint:      "abc123",
		ProcessingStatus: "complete",
	}

	_, err = InsertVersionTx(tx, versionRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("InsertVersionTx returned error: %v", err)
	}

	tx.Commit()

	status, err := GetProcessingStatus(db, "/Видео/Отечественные/The Gate (2023)/The Gate (2023).mkv")
	if err != nil {
		t.Fatalf("GetProcessingStatus returned error: %v", err)
	}
	if status != "complete" {
		t.Errorf("expected processing status 'complete', got %q", status)
	}

	status, err = GetProcessingStatusByFingerprint(db, "abc123")
	if err != nil {
		t.Fatalf("GetProcessingStatusByFingerprint returned error: %v", err)
	}
	if status != "complete" {
		t.Errorf("expected processing status 'complete', got %q", status)
	}
}

// TestUpdateProcessingStatus tests updating processing status.
func TestUpdateProcessingStatus(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	movieRow := MovieRow{
		CanonicalTitle: "Test Movie",
		Year:           2023,
		TMDBID:         12345,
		IMDBID:         "tt1234567",
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin returned error: %v", err)
	}

	movieID, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("UpsertMovieTx returned error: %v", err)
	}

	versionRow := VersionRow{
		MovieID:          movieID,
		EndpointID:       "endpoint-a",
		DirectoryPath:    "/Видео/Отечественные/The Gate (2023)",
		FilePath:         "/Видео/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		RemoteURL:        "smb://nas-a.example/<share>/<movies-dir>/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		Quality:          "1080p",
		QualityLabel:     "1080p WEB-DL",
		QualityScore:     85,
		Fingerprint:      "abc123",
		ProcessingStatus: "pending",
	}

	versionID, err := InsertVersionTx(tx, versionRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("InsertVersionTx returned error: %v", err)
	}

	tx.Commit()

	if err := UpdateProcessingStatus(db, versionID, "complete"); err != nil {
		t.Fatalf("UpdateProcessingStatus returned error: %v", err)
	}

	status, err := GetProcessingStatus(db, "/Видео/Отечественные/The Gate (2023)/The Gate (2023).mkv")
	if err != nil {
		t.Fatalf("GetProcessingStatus returned error: %v", err)
	}
	if status != "complete" {
		t.Errorf("expected processing status 'complete', got %q", status)
	}
}

// TestCountByFingerprint tests counting versions by fingerprint.
func TestCountByFingerprint(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	movieRow := MovieRow{
		CanonicalTitle: "Test Movie",
		Year:           2023,
		TMDBID:         12345,
		IMDBID:         "tt1234567",
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin returned error: %v", err)
	}

	movieID, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("UpsertMovieTx returned error: %v", err)
	}

	versionRow1 := VersionRow{
		MovieID:          movieID,
		EndpointID:       "endpoint-a",
		DirectoryPath:    "/Видео/Отечественные/The Gate (2023)",
		FilePath:         "/Видео/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		RemoteURL:        "smb://nas-a.example/<share>/<movies-dir>/Отечественные/The Gate (2023)/The Gate (2023).mkv",
		Quality:          "1080p",
		QualityLabel:     "1080p WEB-DL",
		QualityScore:     85,
		Fingerprint:      "abc123",
		ProcessingStatus: "complete",
	}

	_, err = InsertVersionTx(tx, versionRow1)
	if err != nil {
		tx.Rollback()
		t.Fatalf("InsertVersionTx returned error: %v", err)
	}

	versionRow2 := VersionRow{
		MovieID:          movieID,
		EndpointID:       "endpoint-a",
		DirectoryPath:    "/Видео/Отечественные/The Gate (2023)",
		FilePath:         "/Видео/Отечественные/The Gate (2023)/The Gate (2023).mp4",
		RemoteURL:        "smb://nas-a.example/<share>/<movies-dir>/Отечественные/The Gate (2023)/The Gate (2023).mp4",
		Quality:          "720p",
		QualityLabel:     "720p WEBRip",
		QualityScore:     60,
		Fingerprint:      "abc123",
		ProcessingStatus: "complete",
	}

	_, err = InsertVersionTx(tx, versionRow2)
	if err != nil {
		tx.Rollback()
		t.Fatalf("InsertVersionTx returned error: %v", err)
	}

	tx.Commit()

	count, err := CountByFingerprint(db, "abc123")
	if err != nil {
		t.Fatalf("CountByFingerprint returned error: %v", err)
	}
	if count != 2 {
		t.Errorf("expected 2 versions, got %d", count)
	}
}

// TestCountVersionsByMovie tests counting versions by movie.
func TestCountVersionsByMovie(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	defer db.Close()

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate returned error: %v", err)
	}

	movieRow := MovieRow{
		CanonicalTitle: "Test Movie",
		Year:           2023,
		TMDBID:         12345,
		IMDBID:         "tt1234567",
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin returned error: %v", err)
	}

	movieID, err := UpsertMovieTx(tx, movieRow)
	if err != nil {
		tx.Rollback()
		t.Fatalf("UpsertMovieTx returned error: %v", err)
	}

	// Three versions of one film are three *different files*: distinct paths and
	// distinct fingerprints. Reusing one path here only worked because there was no
	// uniqueness guarantee; movie_versions now enforces one row per (movie, file).
	for i := 0; i < 3; i++ {
		fileName := fmt.Sprintf("The Gate (2023) - copy %d.mkv", i+1)
		versionRow := VersionRow{
			MovieID:       movieID,
			EndpointID:    "endpoint-a",
			DirectoryPath: "/Видео/Отечественные/The Gate (2023)",
			FilePath:      "/Видео/Отечественные/The Gate (2023)/" + fileName,
			RemoteURL:     "smb://nas-a.example/<share>/<movies-dir>/Отечественные/The Gate (2023)/" + fileName,
			Quality:       "1080p",
			QualityLabel:  "1080p WEB-DL",
			QualityScore:  85,
			Fingerprint:   fmt.Sprintf("abc123-%d", i+1),
		}
		_, err = InsertVersionTx(tx, versionRow)
		if err != nil {
			tx.Rollback()
			t.Fatalf("InsertVersionTx returned error: %v", err)
		}
	}

	tx.Commit()

	count, err := CountVersionsByMovie(db, movieID)
	if err != nil {
		t.Fatalf("CountVersionsByMovie returned error: %v", err)
	}
	if count != 3 {
		t.Errorf("expected 3 versions, got %d", count)
	}
}
