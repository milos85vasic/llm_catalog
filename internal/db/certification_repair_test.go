package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// A score must be moved into score_imdb, not thrown away, when it is found in the
// certification column - and a genuine age rating must be left alone.
//
// History: movieRowFromMovie seeded Certification from movie.Rating, so films with no age
// rating kept a score such as "6.6" there, and because the country lookup was guarded on the
// column being empty the real rating could never replace it. In the live catalogue all 621
// affected rows had score_imdb = 0, so simply clearing the column would have destroyed the only
// copy of the score. That is why the repair moves rather than deletes.
func TestMigrate_MovesCertificationScoresIntoScoreIMDB(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "cert.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer database.Close()

	if _, err := database.Exec(Schema); err != nil {
		t.Fatalf("schema: %v", err)
	}

	// Seed rows the way the old mapping left them.
	seed := []struct {
		title, certification string
		scoreIMDB            float64
	}{
		{"Score Only", "6.6", 0},        // a score with nowhere else to live
		{"Score Duplicate", "7.1", 7.1}, // score already present: must not be overwritten
		{"Real Rating", "PG-13", 0},     // a genuine certificate
		{"Integer Rating", "18", 0},     // UK age rating, no decimal: must survive
		{"Empty", "", 0},                // nothing to do
	}
	for _, row := range seed {
		if _, err := database.Exec(
			`INSERT INTO movies (canonical_title, certification, score_imdb, created_at, updated_at)
			 VALUES (?, ?, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			row.title, row.certification, row.scoreIMDB,
		); err != nil {
			t.Fatalf("seed %s: %v", row.title, err)
		}
	}

	if err := Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	read := func(title string) (cert sql.NullString, score float64) {
		t.Helper()
		if err := database.QueryRow(
			`SELECT certification, COALESCE(score_imdb,0) FROM movies WHERE canonical_title = ?`, title,
		).Scan(&cert, &score); err != nil {
			t.Fatalf("read %s: %v", title, err)
		}
		return cert, score
	}

	// The score moved into the column that means "score", and the certificate is now empty.
	if cert, score := read("Score Only"); cert.Valid || score != 6.6 {
		t.Errorf("Score Only: certification=%v score_imdb=%v, want certification cleared and score 6.6",
			cert, score)
	}
	// An already-correct score is not clobbered.
	if cert, score := read("Score Duplicate"); cert.Valid || score != 7.1 {
		t.Errorf("Score Duplicate: certification=%v score_imdb=%v, want cleared and 7.1", cert, score)
	}
	// Genuine certificates survive untouched.
	if cert, _ := read("Real Rating"); !cert.Valid || cert.String != "PG-13" {
		t.Errorf("Real Rating: certification=%v, want PG-13 preserved", cert)
	}
	if cert, _ := read("Integer Rating"); !cert.Valid || cert.String != "18" {
		t.Errorf("Integer Rating: certification=%v, want 18 preserved (an age rating, not a score)", cert)
	}
	if cert, _ := read("Empty"); cert.Valid && cert.String != "" {
		t.Errorf("Empty: certification=%v, want empty", cert)
	}

	// Idempotent: a second migration must change nothing further.
	if err := Migrate(database); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if cert, score := read("Score Only"); cert.Valid || score != 6.6 {
		t.Errorf("after second migrate: certification=%v score=%v", cert, score)
	}
}
