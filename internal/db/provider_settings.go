package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"llm-catalog/pkg/provider"
)

// ProviderSettingsStore persists operator overrides for a provider's enabled flag
// and selection priority.
//
// It implements provider.Store, which the registry calls on every enable or
// priority change: the registry persists first and only then mutates memory, so
// a write that cannot be saved is reported as an error instead of letting the
// running configuration silently disagree with what is on disk. The store is
// therefore the durability boundary for FR-005 (a disabled provider stays
// disabled across a restart).
type ProviderSettingsStore struct {
	database *sql.DB

	// mu serialises writes, the same discipline ProviderStateManager uses for its
	// read-modify-write cycles. SQLite already serialises individual statements,
	// but a single writer path keeps concurrent PATCH requests from queueing on
	// the connection pool and turning a benign contention into SQLITE_BUSY.
	mu sync.Mutex
}

// NewProviderSettingsStore returns a settings store backed by database.
func NewProviderSettingsStore(database *sql.DB) *ProviderSettingsStore {
	return &ProviderSettingsStore{database: database}
}

// LoadProviderSettings returns every persisted override, keyed by provider id.
//
// A nil Enabled or Priority means "the operator never set this field", which is
// not the same as setting it to false or 0: the registry only applies the
// non-nil halves, leaving the registered configuration default in place. Rows
// for providers that no longer exist in the build are returned too; the registry
// ignores them by design.
func (s *ProviderSettingsStore) LoadProviderSettings(ctx context.Context) (map[string]provider.Setting, error) {
	rows, err := s.database.QueryContext(ctx,
		`SELECT provider_id, enabled, priority FROM provider_settings`)
	if err != nil {
		return nil, fmt.Errorf("query provider settings: %w", err)
	}
	defer rows.Close()

	settings := make(map[string]provider.Setting)
	for rows.Next() {
		var (
			id       string
			enabled  sql.NullInt64
			priority sql.NullInt64
		)
		if err := rows.Scan(&id, &enabled, &priority); err != nil {
			return nil, fmt.Errorf("scan provider setting: %w", err)
		}
		var setting provider.Setting
		if enabled.Valid {
			enabledValue := enabled.Int64 != 0
			setting.Enabled = &enabledValue
		}
		if priority.Valid {
			priorityValue := int(priority.Int64)
			setting.Priority = &priorityValue
		}
		settings[id] = setting
	}
	// A mid-iteration failure must not be reported as a complete, truncated set of
	// overrides: that would start the service with the operator's choices silently
	// reverted to defaults.
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load provider settings: %w", err)
	}
	return settings, nil
}

// SaveProviderSetting persists one provider's override.
//
// The write is a single idempotent UPSERT: repeating the same call leaves one row
// with the same values, so a retried PATCH cannot accumulate duplicates. Only the
// non-nil fields of setting are written; a nil field keeps whatever is already
// stored (and stays "not overridden" for a provider that has no row yet).
//
// A setting with nothing to say is a no-op rather than a row of defaults: writing
// a row would claim the operator chose the values, and the registry would then
// apply them over the registered configuration defaults.
func (s *ProviderSettingsStore) SaveProviderSetting(ctx context.Context, providerID string, setting provider.Setting) error {
	if providerID == "" {
		return fmt.Errorf("save provider setting: empty provider id")
	}
	if setting.Enabled == nil && setting.Priority == nil {
		return nil
	}

	var enabled any // nil encodes "leave the stored value untouched"
	if setting.Enabled != nil {
		enabled = boolToInt(*setting.Enabled)
	}
	var priority any
	if setting.Priority != nil {
		priority = *setting.Priority
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// The two COALESCE clauses are what make a partial update partial: excluded
	// holds the candidate row, and a NULL candidate defers to the stored column. On
	// insert (no stored column at all) the NULL survives, which Load maps back to
	// "no override".
	if _, err := s.database.ExecContext(ctx,
		`INSERT INTO provider_settings (provider_id, enabled, priority, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(provider_id) DO UPDATE SET
		     enabled = COALESCE(excluded.enabled, provider_settings.enabled),
		     priority = COALESCE(excluded.priority, provider_settings.priority),
		     updated_at = excluded.updated_at`,
		providerID, enabled, priority, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("save provider setting %q: %w", providerID, err)
	}
	return nil
}

// boolToInt maps a Go bool onto the 0/1 INTEGER the schema stores. SQLite has no
// boolean type of its own.
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
