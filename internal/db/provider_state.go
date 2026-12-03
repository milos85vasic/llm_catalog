package db

import (
	"database/sql"
	"fmt"
	"log/slog"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// ProviderState represents the operational state of a movie provider.
type ProviderState struct {
	ProviderName          string     `json:"provider_name"`
	State                 string     `json:"state"` // healthy, cooling_down, testing, auth_failed
	CooldownUntil         time.Time  `json:"cooldown_until"`
	ConsecutiveFailures   int        `json:"consecutive_failures"`
	LastErrorCode         *int       `json:"last_error_code,omitempty"`
	LastErrorMessage      string     `json:"last_error_message,omitempty"`
	LastSuccessAt         *time.Time `json:"last_success_at,omitempty"`
	LastFailureAt         *time.Time `json:"last_failure_at,omitempty"`
	AdminNotifiedAt       *time.Time `json:"admin_notified_at,omitempty"`
	RetryCount            int        `json:"retry_count"`
	TotalRequests         int        `json:"total_requests"`
	TotalTokens           int        `json:"total_tokens"`
	TotalPromptTokens     int        `json:"total_prompt_tokens"`
	TotalCompletionTokens int        `json:"total_completion_tokens"`
	TotalFailures         int        `json:"total_failures"`
	TotalAuthFailures     int        `json:"total_auth_failures"`
	TotalRateLimits       int        `json:"total_rate_limits"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// ProviderEvent represents an audit log entry for provider state changes.
type ProviderEvent struct {
	ID              int64     `json:"id"`
	ProviderName    string    `json:"provider_name"`
	EventType       string    `json:"event_type"` // state_transition, cooldown_start, cooldown_end, test_call, test_success, test_failure, admin_notified
	OldState        *string   `json:"old_state,omitempty"`
	NewState        *string   `json:"new_state,omitempty"`
	ErrorCode       *int      `json:"error_code,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
	CooldownSeconds *int      `json:"cooldown_seconds,omitempty"`
	RetryCount      *int      `json:"retry_count,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// ProviderStateManager manages provider cooldown and retry state.
type ProviderStateManager struct {
	database *sql.DB

	// mu serialises read-modify-write cycles on provider_state.
	//
	// Every After* method used to SELECT the row, mutate the struct in Go and
	// write the whole thing back with no guard. All scan workers call these
	// concurrently, so a success racing a failure could resurrect "healthy" and
	// erase a cooldown, and the total_* counters were last-write-wins. The
	// failure-attribution data every retry decision depends on was being
	// silently corrupted.
	mu sync.Mutex
}

// MutateProviderState applies fn to a provider's state while holding mu, then
// persists the result. Read-modify-write must never happen outside this helper.
func (psm *ProviderStateManager) MutateProviderState(providerName string, fn func(*ProviderState) error) error {
	psm.mu.Lock()
	defer psm.mu.Unlock()

	ps, err := psm.GetProviderState(providerName)
	if err != nil {
		return err
	}
	if err := fn(ps); err != nil {
		return err
	}
	return psm.UpdateProviderState(ps)
}

// NewProviderStateManager creates a new provider state manager.
func NewProviderStateManager(database *sql.DB) *ProviderStateManager {
	return &ProviderStateManager{database: database}
}

// ProviderState constants.
const (
	ProviderStateHealthy     = "healthy"
	ProviderStateCoolingDown = "cooling_down"
	ProviderStateTesting     = "testing"
	ProviderStateAuthFailed  = "auth_failed"
)

// ProviderEventType constants.
const (
	EventStateTransition = "state_transition"
	EventCooldownStart   = "cooldown_start"
	EventCooldownEnd     = "cooldown_end"
	EventTestCall        = "test_call"
	EventTestSuccess     = "test_success"
	EventTestFailure     = "test_failure"
	EventAdminNotified   = "admin_notified"
)

// MaxCooldownSeconds is the maximum cooldown cap (5 minutes).
const MaxCooldownSeconds = 300

// MaxTestRetries is the maximum number of test call retries before extending cooldown.
const MaxTestRetries = 3

// ProviderStateConstants defines cooldown defaults per provider (in seconds).
var ProviderStateConstants = map[string]int{
	"tmdb":      1,
	"omdb":      1,
	"fanarttv":  1,
	"watchmode": 1,
	"trakt":     1,
	"simkl":     1,
	"llm":       5, // FCM Router rate limit
	"deepseek":  1, // DeepSeek rate limit
}

// ProviderEndpointTestConfig defines the test endpoint for each provider.
var ProviderEndpointTestConfig = map[string]string{
	"tmdb":      "/3/movie/550",              // Fight Club details
	"omdb":      "/?apikey=TEST&i=tt0110912", // Pulp Fiction
	"fanarttv":  "/movie/550/logo",
	"watchmode": "/title/tt0110912/details",
	"trakt":     "/movies/tt0110912/summary",
	"simkl":     "/search/movie/tt0110912",
	"llm":       "/v1/chat/completions",
	"deepseek":  "/v1/chat/completions",
}

// EnsureTables creates the provider_state and provider_events tables.
func (psm *ProviderStateManager) EnsureTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS provider_state (
    provider_name TEXT PRIMARY KEY,
    state TEXT NOT NULL DEFAULT 'healthy',
    cooldown_until TEXT NOT NULL,
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    last_error_code INTEGER,
    last_error_message TEXT,
    last_success_at TEXT,
    last_failure_at TEXT,
    admin_notified_at TEXT,
    retry_count INTEGER NOT NULL DEFAULT 0,
    total_requests INTEGER NOT NULL DEFAULT 0,
    total_tokens INTEGER NOT NULL DEFAULT 0,
    total_prompt_tokens INTEGER NOT NULL DEFAULT 0,
    total_completion_tokens INTEGER NOT NULL DEFAULT 0,
    total_failures INTEGER NOT NULL DEFAULT 0,
    total_auth_failures INTEGER NOT NULL DEFAULT 0,
    total_rate_limits INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS provider_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_name TEXT NOT NULL,
    event_type TEXT NOT NULL,
    old_state TEXT,
    new_state TEXT,
    error_code INTEGER,
    error_message TEXT,
    cooldown_seconds INTEGER,
    retry_count INTEGER,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_provider_state_cooldown ON provider_state(cooldown_until);
CREATE INDEX IF NOT EXISTS idx_provider_state_state ON provider_state(state);
CREATE INDEX IF NOT EXISTS idx_provider_events_provider ON provider_events(provider_name, created_at);
CREATE INDEX IF NOT EXISTS idx_provider_events_type ON provider_events(event_type);
`
	_, err := psm.database.Exec(schema)
	if err != nil {
		return fmt.Errorf("create provider_state tables: %w", err)
	}
	return nil
}

// GetProviderState returns the current state for a provider, or creates a healthy default.
func (psm *ProviderStateManager) GetProviderState(providerName string) (*ProviderState, error) {
	var ps ProviderState
	var cooldownUntil, createdAt, updatedAt string
	var lastErrorCode, lastErrorMessage sql.NullString
	var lastSuccessAtNull, lastFailureAtNull, adminNotifiedAtNull sql.NullString

	err := psm.database.QueryRow(`
		SELECT provider_name, state, cooldown_until, consecutive_failures,
			last_error_code, last_error_message, last_success_at, last_failure_at,
			admin_notified_at, retry_count, total_requests, total_tokens,
			total_prompt_tokens, total_completion_tokens, total_failures,
			total_auth_failures, total_rate_limits,
			created_at, updated_at
		FROM provider_state WHERE provider_name = ?`,
		providerName,
	).Scan(
		&ps.ProviderName, &ps.State, &cooldownUntil, &ps.ConsecutiveFailures,
		&lastErrorCode, &lastErrorMessage, &lastSuccessAtNull, &lastFailureAtNull,
		&adminNotifiedAtNull, &ps.RetryCount, &ps.TotalRequests,
		&ps.TotalTokens, &ps.TotalPromptTokens, &ps.TotalCompletionTokens,
		&ps.TotalFailures, &ps.TotalAuthFailures, &ps.TotalRateLimits,
		&createdAt, &updatedAt,
	)

	if err == sql.ErrNoRows {
		// Create default healthy state
		now := time.Now().UTC()
		ps = ProviderState{
			ProviderName:        providerName,
			State:               ProviderStateHealthy,
			CooldownUntil:       now,
			ConsecutiveFailures: 0,
			RetryCount:          0,
			CreatedAt:           now,
			UpdatedAt:           now,
		}
		if err := psm.InsertProviderState(&ps); err != nil {
			return nil, fmt.Errorf("insert provider state: %w", err)
		}
		return &ps, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query provider state: %w", err)
	}

	ps.CooldownUntil, _ = time.Parse(time.RFC3339, cooldownUntil)
	ps.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
	ps.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
	if lastErrorCode.Valid {
		var code int
		fmt.Sscanf(lastErrorCode.String, "%d", &code)
		ps.LastErrorCode = &code
	}
	ps.LastErrorMessage = lastErrorMessage.String
	if lastSuccessAtNull.Valid {
		t, _ := time.Parse(time.RFC3339, lastSuccessAtNull.String)
		ps.LastSuccessAt = &t
	}
	if lastFailureAtNull.Valid {
		t, _ := time.Parse(time.RFC3339, lastFailureAtNull.String)
		ps.LastFailureAt = &t
	}
	if adminNotifiedAtNull.Valid {
		t, _ := time.Parse(time.RFC3339, adminNotifiedAtNull.String)
		ps.AdminNotifiedAt = &t
	}
	return &ps, nil
}

// InsertProviderState inserts a new provider state record.
func (psm *ProviderStateManager) InsertProviderState(ps *ProviderState) error {
	_, err := psm.database.Exec(`
		INSERT INTO provider_state (provider_name, state, cooldown_until, consecutive_failures,
			last_error_code, last_error_message, last_success_at, last_failure_at,
			admin_notified_at, retry_count, total_requests, total_tokens,
			total_prompt_tokens, total_completion_tokens, total_failures,
			total_auth_failures, total_rate_limits, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ps.ProviderName, ps.State, ps.CooldownUntil.Format(time.RFC3339),
		ps.ConsecutiveFailures, ps.lastErrorCodeString(), ps.LastErrorMessage,
		ps.lastSuccessAtString(), ps.lastFailureAtString(),
		ps.lastAdminNotifiedAtString(), ps.RetryCount, ps.TotalRequests,
		ps.TotalTokens, ps.TotalPromptTokens, ps.TotalCompletionTokens,
		ps.TotalFailures, ps.TotalAuthFailures, ps.TotalRateLimits,
		ps.CreatedAt.Format(time.RFC3339), ps.UpdatedAt.Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("insert provider state: %w", err)
	}
	return nil
}

// UpdateProviderState updates an existing provider state record.
func (psm *ProviderStateManager) UpdateProviderState(ps *ProviderState) error {
	_, err := psm.database.Exec(`
		UPDATE provider_state SET state = ?, cooldown_until = ?, consecutive_failures = ?,
			last_error_code = ?, last_error_message = ?, last_success_at = ?,
			last_failure_at = ?, admin_notified_at = ?, retry_count = ?,
			total_requests = ?, total_tokens = ?, total_prompt_tokens = ?,
			total_completion_tokens = ?, total_failures = ?,
			total_auth_failures = ?, total_rate_limits = ?,
			updated_at = ?
		WHERE provider_name = ?`,
		ps.State, ps.CooldownUntil.Format(time.RFC3339), ps.ConsecutiveFailures,
		ps.lastErrorCodeString(), ps.LastErrorMessage,
		ps.lastSuccessAtString(), ps.lastFailureAtString(),
		ps.lastAdminNotifiedAtString(), ps.RetryCount,
		ps.TotalRequests, ps.TotalTokens, ps.TotalPromptTokens,
		ps.TotalCompletionTokens, ps.TotalFailures,
		ps.TotalAuthFailures, ps.TotalRateLimits,
		time.Now().UTC().Format(time.RFC3339), ps.ProviderName,
	)
	if err != nil {
		return fmt.Errorf("update provider state: %w", err)
	}
	return nil
}

// GetAllProviderStates returns all provider states, ordered by provider name.
func (psm *ProviderStateManager) GetAllProviderStates() ([]*ProviderState, error) {
	rows, err := psm.database.Query(`
		SELECT provider_name, state, cooldown_until, consecutive_failures,
			last_error_code, last_error_message, last_success_at, last_failure_at,
			admin_notified_at, retry_count, total_requests, total_tokens,
			total_prompt_tokens, total_completion_tokens, total_failures,
			total_auth_failures, total_rate_limits,
			created_at, updated_at
		FROM provider_state ORDER BY provider_name`,
	)
	if err != nil {
		return nil, fmt.Errorf("query provider states: %w", err)
	}
	defer rows.Close()

	var states []*ProviderState
	for rows.Next() {
		var ps ProviderState
		var cooldownUntil, createdAt, updatedAt string
		var lastErrorCode, lastErrorMessage sql.NullString
		var lastSuccessAtNull, lastFailureAtNull, adminNotifiedAtNull sql.NullString

		err := rows.Scan(
			&ps.ProviderName, &ps.State, &cooldownUntil, &ps.ConsecutiveFailures,
			&lastErrorCode, &lastErrorMessage, &lastSuccessAtNull, &lastFailureAtNull,
			&adminNotifiedAtNull, &ps.RetryCount, &ps.TotalRequests,
			&ps.TotalTokens, &ps.TotalPromptTokens, &ps.TotalCompletionTokens,
			&ps.TotalFailures, &ps.TotalAuthFailures, &ps.TotalRateLimits,
			&createdAt, &updatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scan provider state: %w", err)
		}

		ps.CooldownUntil, _ = time.Parse(time.RFC3339, cooldownUntil)
		ps.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
		ps.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
		if lastErrorCode.Valid {
			var code int
			fmt.Sscanf(lastErrorCode.String, "%d", &code)
			ps.LastErrorCode = &code
		}
		ps.LastErrorMessage = lastErrorMessage.String
		if lastSuccessAtNull.Valid {
			t, _ := time.Parse(time.RFC3339, lastSuccessAtNull.String)
			ps.LastSuccessAt = &t
		}
		if lastFailureAtNull.Valid {
			t, _ := time.Parse(time.RFC3339, lastFailureAtNull.String)
			ps.LastFailureAt = &t
		}
		if adminNotifiedAtNull.Valid {
			t, _ := time.Parse(time.RFC3339, adminNotifiedAtNull.String)
			ps.AdminNotifiedAt = &t
		}
		states = append(states, &ps)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate provider states: %w", err)
	}

	return states, nil
}

// RecordProviderEvent records an audit event for a provider state change.
func (psm *ProviderStateManager) RecordProviderEvent(providerName, eventType string,
	oldState, newState *string, errorCode *int, errorMessage string,
	cooldownSeconds *int, retryCount *int) error {
	_, err := psm.database.Exec(`
		INSERT INTO provider_events (provider_name, event_type, old_state, new_state,
			error_code, error_message, cooldown_seconds, retry_count, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		providerName, eventType,
		ptrToString(oldState), ptrToString(newState),
		ptrToInt(errorCode), errorMessage,
		ptrToInt(cooldownSeconds), ptrToInt(retryCount),
		time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("record provider event: %w", err)
	}
	return nil
}

// IsProviderReady checks if a provider is ready to be called (not in cooldown or auth_failed).
func (psm *ProviderStateManager) IsProviderReady(providerName string) (bool, error) {
	psm.mu.Lock()
	defer psm.mu.Unlock()

	ps, err := psm.GetProviderState(providerName)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()

	// Auto-reset auth_failed after cooldown expires (24 hours)
	if ps.State == ProviderStateAuthFailed && now.After(ps.CooldownUntil) {
		ps.State = ProviderStateCoolingDown
		ps.ConsecutiveFailures = 0
		ps.RetryCount = 0
		if err := psm.UpdateProviderState(ps); err != nil {
			slog.Warn("failed to auto-reset auth_failed provider", "provider", providerName, "error", err)
		}
		return true, nil
	}

	if ps.State == ProviderStateAuthFailed {
		return false, nil
	}
	if ps.State == ProviderStateCoolingDown && now.Before(ps.CooldownUntil) {
		return false, nil
	}
	return true, nil
}

// UpdateProviderStateAfterSuccess records a successful API call for a provider.
func (psm *ProviderStateManager) UpdateProviderStateAfterSuccess(providerName string) error {
	psm.mu.Lock()
	defer psm.mu.Unlock()

	ps, err := psm.GetProviderState(providerName)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	ps.State = ProviderStateHealthy
	ps.ConsecutiveFailures = 0
	ps.RetryCount = 0
	ps.LastSuccessAt = &now
	ps.LastErrorCode = nil
	ps.LastErrorMessage = ""
	ps.CooldownUntil = now
	ps.UpdatedAt = now

	if err := psm.UpdateProviderState(ps); err != nil {
		return err
	}
	return psm.RecordProviderEvent(providerName, EventStateTransition,
		nil, &ps.State, nil, "", nil, nil)
}

// UpdateProviderStateAfterFailure records a failed API call for a provider.
func (psm *ProviderStateManager) UpdateProviderStateAfterFailure(providerName string, errorCode int, errorMessage string) error {
	psm.mu.Lock()
	defer psm.mu.Unlock()

	ps, err := psm.GetProviderState(providerName)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	ps.LastErrorCode = &errorCode
	ps.LastErrorMessage = errorMessage
	ps.LastFailureAt = &now
	ps.ConsecutiveFailures++
	ps.UpdatedAt = now
	ps.TotalFailures++

	// Determine new state and cooldown
	// 401/403 are credential failures; 400/404/412/422 mean the request contract
	// or endpoint is wrong. Neither heals by itself during a scan, so they get the
	// same long cooldown instead of an exponential backoff that retries a broken
	// endpoint over and over and keeps an optional provider in the hot path.
	terminal := errorCode == 401 || errorCode == 403 ||
		errorCode == 400 || errorCode == 404 ||
		errorCode == 412 || errorCode == 422

	if terminal {
		ps.State = ProviderStateAuthFailed
		ps.CooldownUntil = now.Add(24 * time.Hour)
		ps.TotalAuthFailures++
		if err := psm.UpdateProviderState(ps); err != nil {
			return err
		}
		// Record admin notification event
		if err := psm.RecordProviderEvent(providerName, EventStateTransition,
			nil, &ps.State, &errorCode, errorMessage, nil, nil); err != nil {
			slog.Warn("record admin notification event failed", "provider", providerName, "error", err)
		}
		// Notify admin
		if err := psm.notifyAdminIfNeeded(providerName, ps); err != nil {
			slog.Warn("admin notification failed", "provider", providerName, "error", err)
		}
		return nil
	}

	// Calculate cooldown with exponential backoff
	baseCooldown := ProviderStateConstants[ps.ProviderName]
	if baseCooldown == 0 {
		baseCooldown = 1
	}
	cooldownSeconds := baseCooldown
	if ps.ConsecutiveFailures > 1 {
		// Cap the exponent: 1 << (n-1) overflows to a negative int at n >= 64,
		// which put cooldown_until in the past and caused a retry storm.
		shift := ps.ConsecutiveFailures - 1
		if shift > 20 {
			shift = 20
		}
		cooldownSeconds = baseCooldown * (1 << shift)
		if cooldownSeconds > MaxCooldownSeconds {
			cooldownSeconds = MaxCooldownSeconds
		}
	}
	ps.CooldownUntil = now.Add(time.Duration(cooldownSeconds) * time.Second)
	ps.State = ProviderStateCoolingDown

	if err := psm.UpdateProviderState(ps); err != nil {
		return err
	}
	return psm.RecordProviderEvent(providerName, EventCooldownStart,
		nil, &ps.State, &errorCode, errorMessage, &cooldownSeconds, nil)
}

// CanAttemptTestCall checks if a provider in cooling_down state can attempt a test call.
func (psm *ProviderStateManager) CanAttemptTestCall(providerName string) (bool, error) {
	ps, err := psm.GetProviderState(providerName)
	if err != nil {
		return false, err
	}
	if ps.State != ProviderStateCoolingDown {
		return false, nil
	}
	if time.Now().Before(ps.CooldownUntil) {
		return false, nil
	}
	return true, nil
}

// UpdateProviderStateAfterTestCall records a test call attempt.
func (psm *ProviderStateManager) UpdateProviderStateAfterTestCall(providerName string, success bool, errorCode *int, errorMessage string) error {
	psm.mu.Lock()
	defer psm.mu.Unlock()

	ps, err := psm.GetProviderState(providerName)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	if success {
		ps.State = ProviderStateHealthy
		ps.ConsecutiveFailures = 0
		ps.RetryCount = 0
		ps.CooldownUntil = now
		ps.LastSuccessAt = &now
		ps.LastErrorCode = nil
		ps.LastErrorMessage = ""
		if err := psm.UpdateProviderState(ps); err != nil {
			return err
		}
		return psm.RecordProviderEvent(providerName, EventTestSuccess,
			nil, &ps.State, nil, "", nil, nil)
	}

	// Test failed
	ps.RetryCount++
	if ps.RetryCount >= MaxTestRetries {
		// Extend cooldown
		cooldownSeconds := ProviderStateConstants[ps.ProviderName]
		if cooldownSeconds == 0 {
			cooldownSeconds = 1
		}
		extendedCooldown := cooldownSeconds * (1 << ps.ConsecutiveFailures)
		if extendedCooldown > MaxCooldownSeconds {
			extendedCooldown = MaxCooldownSeconds
		}
		ps.CooldownUntil = now.Add(time.Duration(extendedCooldown) * time.Second)
		ps.State = ProviderStateCoolingDown
		ps.RetryCount = 0
		if errorCode != nil {
			ps.LastErrorCode = errorCode
		}
		if errorMessage != "" {
			ps.LastErrorMessage = errorMessage
		}
		ps.LastFailureAt = &now
		if err := psm.UpdateProviderState(ps); err != nil {
			return err
		}
		// Notify admin on test failure after retries
		if err := psm.RecordProviderEvent(providerName, EventTestFailure,
			nil, &ps.State, errorCode, errorMessage, &extendedCooldown, nil); err != nil {
			slog.Warn("record test failure event failed", "provider", providerName, "error", err)
		}
		if err := psm.notifyAdminIfNeeded(providerName, ps); err != nil {
			slog.Warn("admin notification failed", "provider", providerName, "error", err)
		}
		return nil
	}

	// Still retrying
	if err := psm.UpdateProviderState(ps); err != nil {
		return err
	}
	return psm.RecordProviderEvent(providerName, EventTestCall,
		nil, &ps.State, errorCode, errorMessage, nil, &ps.RetryCount)
}

// notifyAdminIfNeeded sends an admin notification if the provider has failed 3+ times consecutively.
func (psm *ProviderStateManager) notifyAdminIfNeeded(providerName string, ps *ProviderState) error {
	if ps.ConsecutiveFailures < 3 {
		return nil
	}
	now := time.Now().UTC()
	if ps.AdminNotifiedAt != nil && now.Sub(*ps.AdminNotifiedAt) < time.Hour {
		return nil // Already notified recently
	}
	ps.AdminNotifiedAt = &now
	if err := psm.UpdateProviderState(ps); err != nil {
		return err
	}
	return psm.RecordProviderEvent(providerName, EventAdminNotified,
		nil, &ps.State, ps.LastErrorCode, ps.LastErrorMessage, nil, nil)
}

// Helper methods for NULL-safe conversions

func (ps *ProviderState) lastErrorCodeString() *int {
	return ps.LastErrorCode
}

func (ps *ProviderState) lastSuccessAtString() string {
	if ps.LastSuccessAt == nil {
		return ""
	}
	return ps.LastSuccessAt.Format(time.RFC3339)
}

func (ps *ProviderState) lastFailureAtString() string {
	if ps.LastFailureAt == nil {
		return ""
	}
	return ps.LastFailureAt.Format(time.RFC3339)
}

func (ps *ProviderState) lastAdminNotifiedAtString() string {
	if ps.AdminNotifiedAt == nil {
		return ""
	}
	return ps.AdminNotifiedAt.Format(time.RFC3339)
}

func ptrToString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func ptrToInt(i *int) int {
	if i == nil {
		return 0
	}
	return *i
}
