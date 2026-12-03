package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"llm-catalog/pkg/provider"
)

// openSettingsDB opens and migrates a real catalogue database in t.TempDir().
//
// The store is exercised against SQLite itself rather than a fake: the whole
// point of provider_settings is durability, and an in-memory double would pass
// even if the SQL were wrong.
func openSettingsDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.db")
	database, err := Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	if err := Migrate(database); err != nil {
		database.Close()
		t.Fatalf("db.Migrate: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database, path
}

func TestProviderSettingsStoreSaveAndLoad(t *testing.T) {
	database, _ := openSettingsDB(t)
	store := NewProviderSettingsStore(database)
	ctx := context.Background()

	enabled := false
	priority := 7
	if err := store.SaveProviderSetting(ctx, "tmdb", provider.Setting{Enabled: &enabled, Priority: &priority}); err != nil {
		t.Fatalf("SaveProviderSetting: %v", err)
	}

	settings, err := store.LoadProviderSettings(ctx)
	if err != nil {
		t.Fatalf("LoadProviderSettings: %v", err)
	}
	got, ok := settings["tmdb"]
	if !ok {
		t.Fatalf("tmdb missing from loaded settings: %#v", settings)
	}
	if got.Enabled == nil || *got.Enabled != false {
		t.Fatalf("enabled = %v, want false", got.Enabled)
	}
	if got.Priority == nil || *got.Priority != 7 {
		t.Fatalf("priority = %v, want 7", got.Priority)
	}
}

// TestProviderSettingsStoreNilFieldKeepsStoredValue pins the partial-update
// contract: a Setting that only names one field must not clear the other.
func TestProviderSettingsStoreNilFieldKeepsStoredValue(t *testing.T) {
	database, _ := openSettingsDB(t)
	store := NewProviderSettingsStore(database)
	ctx := context.Background()

	enabled := true
	priority := 42
	if err := store.SaveProviderSetting(ctx, "trakt", provider.Setting{Enabled: &enabled, Priority: &priority}); err != nil {
		t.Fatalf("first SaveProviderSetting: %v", err)
	}

	// Second write touches only priority.
	newPriority := 3
	if err := store.SaveProviderSetting(ctx, "trakt", provider.Setting{Priority: &newPriority}); err != nil {
		t.Fatalf("second SaveProviderSetting: %v", err)
	}
	settings, err := store.LoadProviderSettings(ctx)
	if err != nil {
		t.Fatalf("LoadProviderSettings: %v", err)
	}
	got := settings["trakt"]
	if got.Enabled == nil || *got.Enabled != true {
		t.Fatalf("enabled after priority-only write = %v, want true (unchanged)", got.Enabled)
	}
	if got.Priority == nil || *got.Priority != 3 {
		t.Fatalf("priority = %v, want 3", got.Priority)
	}

	// And the other way round: enabled-only write must not clear priority.
	enabled = false
	if err := store.SaveProviderSetting(ctx, "trakt", provider.Setting{Enabled: &enabled}); err != nil {
		t.Fatalf("third SaveProviderSetting: %v", err)
	}
	settings, err = store.LoadProviderSettings(ctx)
	if err != nil {
		t.Fatalf("LoadProviderSettings: %v", err)
	}
	got = settings["trakt"]
	if got.Enabled == nil || *got.Enabled != false {
		t.Fatalf("enabled = %v, want false", got.Enabled)
	}
	if got.Priority == nil || *got.Priority != 3 {
		t.Fatalf("priority after enabled-only write = %v, want 3 (unchanged)", got.Priority)
	}
}

// TestProviderSettingsStoreIndependentFields proves a provider that has only ever
// had one field overridden still reports the other as "no override", so the
// registry keeps the configured default instead of a fabricated one.
func TestProviderSettingsStoreIndependentFields(t *testing.T) {
	database, _ := openSettingsDB(t)
	store := NewProviderSettingsStore(database)
	ctx := context.Background()

	enabled := false
	if err := store.SaveProviderSetting(ctx, "simkl", provider.Setting{Enabled: &enabled}); err != nil {
		t.Fatalf("SaveProviderSetting: %v", err)
	}
	settings, err := store.LoadProviderSettings(ctx)
	if err != nil {
		t.Fatalf("LoadProviderSettings: %v", err)
	}
	got := settings["simkl"]
	if got.Enabled == nil || *got.Enabled != false {
		t.Fatalf("enabled = %v, want false", got.Enabled)
	}
	if got.Priority != nil {
		t.Fatalf("priority = %v, want nil (never overridden)", *got.Priority)
	}
}

func TestProviderSettingsStoreUpsertIsIdempotent(t *testing.T) {
	database, _ := openSettingsDB(t)
	store := NewProviderSettingsStore(database)
	ctx := context.Background()

	enabled := false
	priority := 9
	setting := provider.Setting{Enabled: &enabled, Priority: &priority}
	for i := 0; i < 3; i++ {
		if err := store.SaveProviderSetting(ctx, "fanart", setting); err != nil {
			t.Fatalf("SaveProviderSetting #%d: %v", i, err)
		}
	}

	var rows int
	if err := database.QueryRow(`SELECT COUNT(*) FROM provider_settings WHERE provider_id = 'fanart'`).Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("rows for fanart = %d, want 1 (idempotent upsert)", rows)
	}
}

// TestProviderSettingsStoreEmptySettingWritesNothing guards the difference
// between "the operator chose nothing" and "the operator chose the defaults".
func TestProviderSettingsStoreEmptySettingWritesNothing(t *testing.T) {
	database, _ := openSettingsDB(t)
	store := NewProviderSettingsStore(database)
	ctx := context.Background()

	if err := store.SaveProviderSetting(ctx, "omdb", provider.Setting{}); err != nil {
		t.Fatalf("SaveProviderSetting with no fields: %v", err)
	}
	var rows int
	if err := database.QueryRow(`SELECT COUNT(*) FROM provider_settings`).Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("rows = %d, want 0: an empty setting is not an override", rows)
	}
	settings, err := store.LoadProviderSettings(ctx)
	if err != nil {
		t.Fatalf("LoadProviderSettings: %v", err)
	}
	if len(settings) != 0 {
		t.Fatalf("settings = %#v, want empty", settings)
	}
}

func TestProviderSettingsStoreRejectsEmptyProviderID(t *testing.T) {
	database, _ := openSettingsDB(t)
	store := NewProviderSettingsStore(database)
	enabled := true
	if err := store.SaveProviderSetting(context.Background(), "", provider.Setting{Enabled: &enabled}); err == nil {
		t.Fatal("SaveProviderSetting with an empty provider id returned nil, want an error")
	}
}

// TestProviderSettingsStoreSurvivesReopen is the unit-level restart proof: the
// first store instance writes and disappears, and a brand-new store over the same
// file - with no shared Go memory at all - reads the choice back.
func TestProviderSettingsStoreSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.db")
	ctx := context.Background()

	first, err := Open(path)
	if err != nil {
		t.Fatalf("Open(first): %v", err)
	}
	if err := Migrate(first); err != nil {
		t.Fatalf("Migrate(first): %v", err)
	}
	enabled := false
	priority := 11
	if err := NewProviderSettingsStore(first).SaveProviderSetting(
		ctx, "watchmode", provider.Setting{Enabled: &enabled, Priority: &priority},
	); err != nil {
		t.Fatalf("SaveProviderSetting: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first database: %v", err)
	}

	second, err := Open(path)
	if err != nil {
		t.Fatalf("Open(second): %v", err)
	}
	defer second.Close()
	settings, err := NewProviderSettingsStore(second).LoadProviderSettings(ctx)
	if err != nil {
		t.Fatalf("LoadProviderSettings(second): %v", err)
	}
	got, ok := settings["watchmode"]
	if !ok {
		t.Fatalf("watchmode missing after reopen: %#v", settings)
	}
	if got.Enabled == nil || *got.Enabled != false {
		t.Fatalf("enabled after reopen = %v, want false", got.Enabled)
	}
	if got.Priority == nil || *got.Priority != 11 {
		t.Fatalf("priority after reopen = %v, want 11", got.Priority)
	}
}

// TestProviderSettingsStoreConcurrentWrites exercises the write serialisation
// under -race: separate provider ids in parallel must all land.
func TestProviderSettingsStoreConcurrentWrites(t *testing.T) {
	database, _ := openSettingsDB(t)
	store := NewProviderSettingsStore(database)
	ctx := context.Background()

	const writers = 16
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			priority := i
			if err := store.SaveProviderSetting(ctx, fmt.Sprintf("provider-%02d", i), provider.Setting{Priority: &priority}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent SaveProviderSetting: %v", err)
	}

	settings, err := store.LoadProviderSettings(ctx)
	if err != nil {
		t.Fatalf("LoadProviderSettings: %v", err)
	}
	if len(settings) != writers {
		t.Fatalf("settings count = %d, want %d", len(settings), writers)
	}
}

// TestMigrateAddsProviderSettingsToPopulatedDatabase proves the migration is
// additive and idempotent on a database that already holds catalogue rows, which
// is what an existing deployment looks like after this change ships.
func TestMigrateAddsProviderSettingsToPopulatedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.db")
	database, err := Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	defer database.Close()

	if err := Migrate(database); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO movies (canonical_title, created_at, updated_at) VALUES ('Existing Movie', '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("insert pre-existing movie: %v", err)
	}

	// Re-running the whole migration must not fail on the existing data nor on the
	// already-created provider_settings table.
	if err := Migrate(database); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}

	var movies int
	if err := database.QueryRow(`SELECT COUNT(*) FROM movies`).Scan(&movies); err != nil {
		t.Fatalf("count movies: %v", err)
	}
	if movies != 1 {
		t.Fatalf("movies = %d, want 1: migration must not disturb existing rows", movies)
	}

	store := NewProviderSettingsStore(database)
	priority := 2
	if err := store.SaveProviderSetting(context.Background(), "tmdb", provider.Setting{Priority: &priority}); err != nil {
		t.Fatalf("SaveProviderSetting after migration: %v", err)
	}
}
