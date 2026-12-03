package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// openRefreshTestDB returns a migrated database in a temporary directory.
func openRefreshTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := Open(filepath.Join(t.TempDir(), "refresh.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return database
}

// withTx runs fn inside a transaction and commits it.
func withTx(t *testing.T, database *sql.DB, fn func(tx *sql.Tx) (int64, error)) (int64, error) {
	t.Helper()
	tx, err := database.Begin()
	if err != nil {
		return 0, err
	}
	id, err := fn(tx)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	return id, nil
}

// Re-enriching a movie that is already catalogued must actually store the new result.
//
// This began as an investigation into why an external provider's contribution never appeared
// in the database: the provider was demonstrably called and its source appended in memory, yet
// the row was unchanged. The cause was this upsert's UPDATE branch, which wrote only nine
// columns. Everything else the enricher produces - enrichment_sources, last_enriched_at,
// genres, cast, poster and artwork paths, runtime, certification - was silently discarded for
// every movie after its first insert, which made re-enrichment close to a no-op.
func TestUpsertMovieTx_RefreshesEnrichmentFieldsOnExistingMovie(t *testing.T) {
	database := openRefreshTestDB(t)

	first := MovieRow{
		CanonicalTitle:    "Gagarin: First in Space",
		Year:              2013,
		TMDBID:            199327,
		Plot:              "initial plot",
		EnrichmentStatus:  "complete",
		EnrichmentSources: `["tmdb"]`,
		LastEnrichedAt:    "2026-01-01T00:00:00Z",
	}
	id, err := withTx(t, database, func(tx *sql.Tx) (int64, error) {
		return UpsertMovieTx(tx, first)
	})
	if err != nil {
		t.Fatalf("first insert: %v", err)
	}

	// The second pass carries what a later enrichment run produced.
	second := MovieRow{
		CanonicalTitle:    "Gagarin: First in Space",
		Year:              2013,
		TMDBID:            199327,
		Plot:              "a longer, better plot",
		Genres:            `["drama","history"]`,
		PosterPath:        "/poster.jpg",
		Runtime:           108,
		Certification:     "PG-13",
		EnrichmentStatus:  "complete",
		EnrichmentSources: `["tmdb","watchmode","trakt","sample"]`,
		LastEnrichedAt:    "2026-12-03T22:00:00Z",
	}
	again, err := withTx(t, database, func(tx *sql.Tx) (int64, error) {
		return UpsertMovieTx(tx, second)
	})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if again != id {
		t.Fatalf("upsert created a new row (%d) instead of updating %d", again, id)
	}

	var (
		plot, genres, poster, sources, lastEnriched, certification string
		runtime                                                    int
	)
	if err := database.QueryRow(
		`SELECT COALESCE(plot,''), COALESCE(genres,''), COALESCE(poster_path,''),
		        COALESCE(enrichment_sources,''), COALESCE(last_enriched_at,''),
		        COALESCE(certification,''), COALESCE(runtime,0)
		 FROM movies WHERE id = ?`, id,
	).Scan(&plot, &genres, &poster, &sources, &lastEnriched, &certification, &runtime); err != nil {
		t.Fatalf("read back: %v", err)
	}

	if plot != "a longer, better plot" {
		t.Errorf("plot = %q, want the refreshed value", plot)
	}
	if genres != `["drama","history"]` {
		t.Errorf("genres = %q, want the refreshed value", genres)
	}
	if poster != "/poster.jpg" {
		t.Errorf("poster_path = %q, want the refreshed value", poster)
	}
	if runtime != 108 {
		t.Errorf("runtime = %d, want 108", runtime)
	}
	if certification != "PG-13" {
		t.Errorf("certification = %q, want PG-13", certification)
	}
	if sources != `["tmdb","watchmode","trakt","sample"]` {
		t.Errorf("enrichment_sources = %q, want the refreshed list including the external provider", sources)
	}
	if lastEnriched != "2026-12-03T22:00:00Z" {
		t.Errorf("last_enriched_at = %q, want the refreshed timestamp", lastEnriched)
	}
}

// An empty incoming value must not erase what is already stored: a provider that returns
// nothing for a field is not a statement that the field should be cleared.
func TestUpsertMovieTx_EmptyValuesDoNotEraseStoredFields(t *testing.T) {
	database := openRefreshTestDB(t)

	id, err := withTx(t, database, func(tx *sql.Tx) (int64, error) {
		return UpsertMovieTx(tx, MovieRow{
			CanonicalTitle: "Keep Me", Year: 2001, TMDBID: 42,
			Plot: "stored plot", PosterPath: "/stored.jpg", Runtime: 99,
			EnrichmentSources: `["tmdb"]`, LastEnrichedAt: "2026-01-01T00:00:00Z",
		})
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	if _, err := withTx(t, database, func(tx *sql.Tx) (int64, error) {
		return UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Keep Me", Year: 2001, TMDBID: 42})
	}); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	var plot, poster, sources string
	var runtime int
	if err := database.QueryRow(
		`SELECT COALESCE(plot,''), COALESCE(poster_path,''), COALESCE(enrichment_sources,''),
		        COALESCE(runtime,0) FROM movies WHERE id = ?`, id,
	).Scan(&plot, &poster, &sources, &runtime); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if plot != "stored plot" || poster != "/stored.jpg" || runtime != 99 || sources != `["tmdb"]` {
		t.Fatalf("empty values erased stored fields: plot=%q poster=%q runtime=%d sources=%q",
			plot, poster, runtime, sources)
	}
}
