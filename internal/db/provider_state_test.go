package db

import (
	"database/sql"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// TestProviderStateManager_HealthyToCoolingDown tests that a provider transitions
// from healthy to cooling_down after a failure.
func TestProviderStateManager_HealthyToCoolingDown(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	_ = db

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	psm := NewProviderStateManager(db)

	// Initially healthy
	ps, err := psm.GetProviderState("tmdb")
	if err != nil {
		t.Fatalf("GetProviderState failed: %v", err)
	}
	if ps.State != ProviderStateHealthy {
		t.Fatalf("expected healthy state, got %s", ps.State)
	}

	// Record a failure
	err = psm.UpdateProviderStateAfterFailure("tmdb", 429, "rate limit exceeded")
	if err != nil {
		t.Fatalf("UpdateProviderStateAfterFailure failed: %v", err)
	}

	ps, err = psm.GetProviderState("tmdb")
	if err != nil {
		t.Fatalf("GetProviderState failed: %v", err)
	}
	if ps.State != ProviderStateCoolingDown {
		t.Fatalf("expected cooling_down state, got %s", ps.State)
	}
	if ps.ConsecutiveFailures != 1 {
		t.Fatalf("expected consecutive_failures=1, got %d", ps.ConsecutiveFailures)
	}
	if ps.LastErrorCode == nil || *ps.LastErrorCode != 429 {
		t.Fatalf("expected error_code=429, got %v", ps.LastErrorCode)
	}
	if ps.LastErrorMessage != "rate limit exceeded" {
		t.Fatalf("expected error_message='rate limit exceeded', got %q", ps.LastErrorMessage)
	}
}

// TestProviderStateManager_AuthFailed transitions to auth_failed on 401/403.
func TestProviderStateManager_AuthFailed(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	_ = db

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	psm := NewProviderStateManager(db)

	// Simulate 401 Unauthorized
	err = psm.UpdateProviderStateAfterFailure("tmdb", 401, "Invalid API key")
	if err != nil {
		t.Fatalf("UpdateProviderStateAfterFailure failed: %v", err)
	}

	ps, err := psm.GetProviderState("tmdb")
	if err != nil {
		t.Fatalf("GetProviderState failed: %v", err)
	}
	if ps.State != ProviderStateAuthFailed {
		t.Fatalf("expected auth_failed state, got %s", ps.State)
	}
}

// TestProviderStateManager_SuccessAfterFailure returns to healthy after success.
func TestProviderStateManager_SuccessAfterFailure(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	_ = db

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	psm := NewProviderStateManager(db)

	// First fail
	err = psm.UpdateProviderStateAfterFailure("tmdb", 429, "rate limit exceeded")
	if err != nil {
		t.Fatalf("UpdateProviderStateAfterFailure failed: %v", err)
	}

	// Then succeed
	err = psm.UpdateProviderStateAfterSuccess("tmdb")
	if err != nil {
		t.Fatalf("UpdateProviderStateAfterSuccess failed: %v", err)
	}

	ps, err := psm.GetProviderState("tmdb")
	if err != nil {
		t.Fatalf("GetProviderState failed: %v", err)
	}
	if ps.State != ProviderStateHealthy {
		t.Fatalf("expected healthy state after success, got %s", ps.State)
	}
	if ps.ConsecutiveFailures != 0 {
		t.Fatalf("expected consecutive_failures=0, got %d", ps.ConsecutiveFailures)
	}
	if ps.LastErrorCode != nil {
		t.Fatalf("expected last_error_code=nil, got %v", *ps.LastErrorCode)
	}
}

// TestProviderStateManager_CooldownExpiration checks that provider is NOT ready
// while in cooldown.
func TestProviderStateManager_CooldownExpiration(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	_ = db

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	psm := NewProviderStateManager(db)

	// Set cooldown in the future
	ps, err := psm.GetProviderState("tmdb")
	if err != nil {
		t.Fatalf("GetProviderState failed: %v", err)
	}
	ps.State = ProviderStateCoolingDown
	ps.CooldownUntil = time.Now().Add(time.Hour)
	if err := psm.UpdateProviderState(ps); err != nil {
		t.Fatalf("UpdateProviderState failed: %v", err)
	}

	// Should not be ready
	ready, err := psm.IsProviderReady("tmdb")
	if err != nil {
		t.Fatalf("IsProviderReady failed: %v", err)
	}
	if ready {
		t.Fatal("expected not ready while in cooldown")
	}
}

// TestProviderStateManager_GetAllProviderStates returns all provider states.
func TestProviderStateManager_GetAllProviderStates(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	_ = db

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	psm := NewProviderStateManager(db)

	// Initially no providers
	states, err := psm.GetAllProviderStates()
	if err != nil {
		t.Fatalf("GetAllProviderStates failed: %v", err)
	}
	if len(states) != 0 {
		t.Fatalf("expected 0 states initially, got %d", len(states))
	}

	// Add a provider
	err = psm.UpdateProviderStateAfterFailure("tmdb", 429, "rate limit")
	if err != nil {
		t.Fatalf("UpdateProviderStateAfterFailure failed: %v", err)
	}

	states, err = psm.GetAllProviderStates()
	if err != nil {
		t.Fatalf("GetAllProviderStates failed: %v", err)
	}
	if len(states) != 1 {
		t.Fatalf("expected 1 state, got %d", len(states))
	}
	if states[0].ProviderName != "tmdb" {
		t.Fatalf("expected provider_name=tmdb, got %s", states[0].ProviderName)
	}
	if states[0].State != ProviderStateCoolingDown {
		t.Fatalf("expected cooling_down state, got %s", states[0].State)
	}
}

// TestProviderStateManager_ConsecutiveFailuresBackoff tests exponential backoff.
func TestProviderStateManager_ConsecutiveFailuresBackoff(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	_ = db

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	psm := NewProviderStateManager(db)

	// First failure: base cooldown (1s for TMDB)
	err = psm.UpdateProviderStateAfterFailure("tmdb", 429, "rate limit")
	if err != nil {
		t.Fatalf("UpdateProviderStateAfterFailure failed: %v", err)
	}
	ps, _ := psm.GetProviderState("tmdb")
	firstCooldown := ps.CooldownUntil

	// Second failure: double cooldown (2s)
	err = psm.UpdateProviderStateAfterFailure("tmdb", 429, "rate limit")
	if err != nil {
		t.Fatalf("UpdateProviderStateAfterFailure failed: %v", err)
	}
	ps, _ = psm.GetProviderState("tmdb")
	secondCooldown := ps.CooldownUntil

	// Second cooldown should be longer than first
	if !secondCooldown.After(firstCooldown) {
		t.Fatalf("expected second cooldown to be longer than first")
	}
}

// TestProviderStateManager_UnknownProvider creates healthy default for unknown provider.
func TestProviderStateManager_UnknownProvider(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	_ = db

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	psm := NewProviderStateManager(db)

	ps, err := psm.GetProviderState("nonexistent_provider")
	if err != nil {
		t.Fatalf("GetProviderState failed: %v", err)
	}
	if ps.State != ProviderStateHealthy {
		t.Fatalf("expected healthy state for unknown provider, got %s", ps.State)
	}
	if ps.ProviderName != "nonexistent_provider" {
		t.Fatalf("expected provider_name=nonexistent_provider, got %s", ps.ProviderName)
	}
}

// TestProviderState_ConcurrentUpdatesDoNotLoseCounters is the regression test for
// a race that silently corrupted failure attribution. UpdateProviderStateAfterFailure
// used to SELECT the row, mutate it in Go and write the whole struct back with no
// guard, so concurrent scan workers overwrote each other: counters were
// last-write-wins and a success racing a failure could resurrect "healthy" and
// erase a cooldown. Every retry decision downstream depended on that data.
func TestProviderState_ConcurrentUpdatesDoNotLoseCounters(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	psm := NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		t.Fatalf("ensure tables: %v", err)
	}
	if _, err := psm.GetProviderState("racer"); err != nil {
		t.Fatalf("seed provider: %v", err)
	}

	const workers = 24
	const perWorker = 8

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				if err := psm.UpdateProviderStateAfterFailure("racer", 500, "boom"); err != nil {
					t.Errorf("record failure: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	state, err := psm.GetProviderState("racer")
	if err != nil {
		t.Fatalf("get state: %v", err)
	}

	want := workers * perWorker
	if state.TotalFailures != want {
		t.Errorf("total_failures = %d, want %d (concurrent updates lost increments)",
			state.TotalFailures, want)
	}
	if state.ConsecutiveFailures != want {
		t.Errorf("consecutive_failures = %d, want %d", state.ConsecutiveFailures, want)
	}
}

// TestProviderState_BackoffDoesNotOverflow guards the exponentiation: 1 << (n-1)
// overflows to a negative int once n >= 64, which put cooldown_until in the past
// and turned the cooldown into a retry storm.
func TestProviderState_BackoffDoesNotOverflow(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	psm := NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		t.Fatalf("ensure tables: %v", err)
	}

	ps, err := psm.GetProviderState("overflow")
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	ps.ConsecutiveFailures = 200 // far beyond the shift-overflow threshold
	if err := psm.UpdateProviderState(ps); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	if err := psm.UpdateProviderStateAfterFailure("overflow", 500, "boom"); err != nil {
		t.Fatalf("record failure: %v", err)
	}

	state, err := psm.GetProviderState("overflow")
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	if !state.CooldownUntil.After(time.Now().UTC()) {
		t.Errorf("cooldown_until = %v is not in the future: backoff overflowed", state.CooldownUntil)
	}
	if state.ConsecutiveFailures <= 200 {
		t.Errorf("consecutive_failures = %d, want > 200", state.ConsecutiveFailures)
	}
}
