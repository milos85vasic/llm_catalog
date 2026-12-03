# Provider Cooldown & Retry System Design

**Date:** 2026-12-03  
**Status:** Draft — pending builder check  
**Approach:** Per-Provider State Machine (Approach A) — APPROVED

---

## 1. Intent and Why

The llm-catalog Phase 1 movie cataloguing utility scrapes SMB movie libraries and enriches metadata via a multi-provider chain (TMDB → Watchmode → Trakt → Simkl → OMDB → LLM via FCM Router). Each provider enforces rate limits, cooldown periods, and error responses. Currently:

- When a provider rate-limits (429) or returns an auth error (401/403), the enricher logs a warning and moves to the next provider.
- There is **no persistent cooldown tracking**, no **test-before-re-enable**, and no **admin notification** on persistent failures.
- Disabled endpoints are skipped entirely (data preserved), but there is no mechanism to retry a provider after a temporary rate limit or auth failure.

This design adds a per-provider state machine that:

1. Tracks per-provider cooldown state (when it can be retried).
2. Performs a **test call** before re-enabling a provider after cooldown expires.
3. Retries the test call 2–3 times with short breaks if it still fails.
4. Extends cooldown (exponential backoff) if tests keep failing.
5. Notifies the system admin on persistent failures (3+ consecutive failures, especially auth errors 401/403).
6. Integrates with the existing enrichment chain so only "ready" providers are called.

---

## 2. Goals, Non-Goals, Anti-Goals

### Goals
- Track per-provider cooldown state persistently (SQLite).
- Before calling a provider, check if it is in cooldown; skip if so.
- On 429: parse `Retry-After` header if present, else use provider-specific default.
- On 401/403: mark provider as `auth_failed`, notify admin, require manual intervention.
- After cooldown expires: send a test call to confirm recovery before re-enabling.
- Test call retries: 2–3 attempts with exponential backoff (1s, 2s, 4s).
- If test still fails after retries: extend cooldown exponentially, notify admin.
- Log all state transitions and cooldown events for auditability.

### Non-Goals
- Automatic token rotation for 401/403 (requires manual admin intervention).
- Per-endpoint rate limiting within a single provider (providers are treated as atomic units).
- Distributed locking across multiple scanner instances (single-instance assumption for Phase 1).

### Anti-Goals
- Do **not** hammer a provider that is still rate-limited.
- Do **not** silently swallow auth failures — they must be escalated.
- Do **not** block the entire scan when one provider is in cooldown; skip to the next provider.

---

## 3. Constraints

- SQLite is the single-writer database; all provider state stored there.
- Single scanner instance (no distributed consensus needed).
- Provider state must survive process restarts.
- Cooldown times must be observable and queryable via SQL.
- Admin notifications must be actionable (provider name, error code, last error message, suggested action).

---

## 4. Approaches Considered

| Approach | Description | Selected? | Reason |
|----------|-------------|-----------|--------|
| **A: Per-Provider State Machine** | Each provider tracks cooldown_until, consecutive_failures, last_error_code, is_healthy. Test-before-re-enable. | **YES** | Most granular control, prevents thrashing, test-before-re-enable is safer. |
| **B: Centralized Circuit Breaker** | Closed/Open/Half-Open states per provider. | No | Less granular; blocks entire provider even if only one endpoint is limited. |
| **C: Token Bucket with Adaptive Backoff** | Tokens replenish at provider-specific rate. | No | More complex to implement correctly; harder to handle auth errors distinctly. |

---

## 5. Provider State Machine

### States

| State | Meaning | Transitions |
|-------|-----------|-------------|
| `healthy` | Provider is operational and can be called. | → `cooling_down` on 429/5xx; → `auth_failed` on 401/403 |
| `cooling_down` | Provider is rate-limited; cooldown timer active. | → `testing` when `cooldown_until` expires; → `auth_failed` if 401/403 during test |
| `testing` | Cooldown expired; test call in progress to verify recovery. | → `healthy` on test success; → `cooling_down` with extended backoff on test failure |
| `auth_failed` | Provider returned 401/403; credentials invalid or expired. | → `cooling_down` only on manual admin reset |

### State Fields (per provider)

| Field | Type | Description |
|-------|------|-------------|
| `provider_name` | TEXT | Primary key (e.g., "tmdb", "omdb", "fanart_tv", "watchmode", "trakt", "simkl", "llm") |
| `state` | TEXT | One of: healthy, cooling_down, testing, auth_failed |
| `cooldown_until` | TEXT (ISO8601) | Timestamp when cooldown expires |
| `consecutive_failures` | INTEGER | Count of consecutive failures |
| `last_error_code` | INTEGER | Last HTTP status code (429, 401, 403, 500, etc.) |
| `last_error_message` | TEXT | Last error message from provider |
| `last_success_at` | TEXT (ISO8601) | Timestamp of last successful call |
| `last_failure_at` | TEXT (ISO8601) | Timestamp of last failure |
| `admin_notified_at` | TEXT (ISO8601) | Timestamp of last admin notification |
| `retry_count` | INTEGER | Number of test-call retries attempted in current testing state |

### State Transition Diagram

```
healthy ──(429/5xx)──> cooling_down ──(cooldown expires)──> testing ──(test success)──> healthy
      ↑                                              │
      │                                              │(test fail, retries exhausted)
      │                                              ▼
      │                                      cooling_down (extended backoff)
      │                                              │
      └──(401/403)──> auth_failed ──(admin reset)──> cooling_down
```

---

## 6. Cooldown Calculation Rules

### 429 (Rate Limited)
1. Check response headers for `Retry-After`. If present, use that value (seconds).
2. If no header, use provider-specific default:
   - TMDB: 1 second (40 req/sec documented ceiling)
   - OMDB: 1 second
   - Fanart.tv: 1 second
   - Watchmode: 1 second
   - Trakt: 1 second
   - Simkl: 1 second
   - FCM Router: 5 seconds (router-level rate limit)
3. Apply exponential backoff multiplier: `cooldown = base_cooldown * (2 ^ consecutive_failures)`, capped at 300 seconds (5 minutes).
4. Set `cooldown_until = now + cooldown`.

### 5xx (Server Error)
- Same as 429 but with a base cooldown of 2 seconds.

### 401/403 (Auth Failed)
- Set state to `auth_failed` immediately.
- Set `cooldown_until` to far future (e.g., 24 hours) to prevent repeated calls.
- Notify admin immediately.
- Requires manual admin reset (token rotation).

### Network/Connection Errors
- Treat as transient: cooldown of 5 seconds, no state change to `auth_failed`.

---

## 7. Test-and-Recover Protocol

### When Cooldown Expires

1. Transition state to `testing`.
2. Send a **test call** to the provider (cheapest endpoint — e.g., TMDB search for a well-known movie, OMDB search by IMDB ID).
3. If test succeeds (HTTP 200):
   - Transition to `healthy`.
   - Reset `consecutive_failures` to 0.
   - Reset `retry_count` to 0.
   - Update `last_success_at`.
4. If test fails:
   - Increment `retry_count`.
   - If `retry_count < 3`: wait `2^(retry_count-1)` seconds, retry test.
   - If `retry_count >= 3`: transition back to `cooling_down` with extended backoff (`cooldown * 2`), reset `retry_count` to 0.
   - Notify admin if this is the 3rd consecutive test failure.

### Test Call Endpoints per Provider

| Provider | Test Endpoint | Expected Response |
|----------|---------------|-------------------|
| TMDB | `GET /3/movie/550` (Fight Club details) | 200 + JSON |
| OMDB | `GET /?apikey=KEY&i=tt0110912` (Pulp Fiction) | 200 + JSON |
| Fanart.tv | `GET /movie/550/logo` | 200 + JSON |
| Watchmode | `GET /title/tt0110912/details?apiKey=KEY` | 200 + JSON |
| Trakt | `GET /movies/tt0110912/summary` | 200 + JSON |
| Simkl | `GET /search/movie/tt0110912?client-id=ID` | 200 + JSON |
| FCM Router | `POST /v1/chat/completions` with minimal prompt | 200 + JSON |

---

## 8. Admin Notification System

### Notification Triggers

| Condition | Notification Type | Message |
|-----------|-------------------|---------|
| 3 consecutive test failures | `provider_stuck` | Provider X has failed N test calls after cooldown. Extended backoff applied. |
| 401/403 auth error | `auth_failure` | Provider X returned 401/403. Token may be expired. Manual rotation required. |
| Provider stuck in auth_failed > 24h | `persistent_auth_failure` | Provider X has been in auth_failed state for >24 hours. Immediate admin action required. |

### Notification Channels (Phase 1)

- **Console log**: Structured JSON log entry with `level=WARN`, `provider`, `error_code`, `message`, `suggested_action`.
- **SQLite `scan_logs` table**: All notifications persisted for auditability.

### Admin Action Required

When a provider is in `auth_failed` state:
1. Rotate API key in `config.yaml`.
2. Reset provider state to `cooling_down` (or `healthy` if confident).
3. Restart scanner to pick up new key.

---

## 9. Database Schema Changes

### New Table: `provider_state`

```sql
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
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_provider_state_cooldown ON provider_state(cooldown_until);
CREATE INDEX IF NOT EXISTS idx_provider_state_state ON provider_state(state);
```

### New Table: `provider_events` (audit log)

```sql
CREATE TABLE IF NOT EXISTS provider_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_name TEXT NOT NULL,
    event_type TEXT NOT NULL, -- state_transition, cooldown_start, cooldown_end, test_call, test_success, test_failure, admin_notified
    old_state TEXT,
    new_state TEXT,
    error_code INTEGER,
    error_message TEXT,
    cooldown_seconds INTEGER,
    retry_count INTEGER,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_provider_events_provider ON provider_events(provider_name, created_at);
CREATE INDEX IF NOT EXISTS idx_provider_events_type ON provider_events(event_type);
```

---

## 10. Integration Points

### Scanner (`internal/scanner/scanner.go`)

Before calling `s.meta.Enrich(ctx, parsed, nil)`:

```go
// Check if provider is in cooldown
providerState, err := db.GetProviderState(database, providerName)
if err == nil && providerState.State == "cooling_down" && now < providerState.CooldownUntil {
    // Skip this provider, log debug message
    continue
}
if err == nil && providerState.State == "auth_failed" {
    // Skip, log warning, notify admin if not already notified
    continue
}
```

After enrichment call:

```go
if err != nil {
    // Determine error code from provider error
    errorCode := extractErrorCode(err)
    db.UpdateProviderStateAfterFailure(database, providerName, errorCode, err.Error())
}
if success {
    db.UpdateProviderStateAfterSuccess(database, providerName)
}
```

### Enricher Chain (`internal/metadata/enricher.go`)

The `Enrich` method already iterates providers sequentially. Add provider state checks before each provider call:

```go
// Before TMDB:
if !isProviderReady(database, "tmdb") {
    slog.Warn("TMDB in cooldown or auth_failed, skipping")
    goto omdbFallback
}
```

### API Server (`cmd/api-gin/main.go`)

Add endpoint: `GET /api/v1/provider-states` — returns current state of all providers for admin monitoring.

---

## 11. Error Code Handling Matrix

| Error Code | Meaning | Action | Cooldown | Admin Notify |
|------------|---------|--------|----------|--------------|
| 200 | Success | Record success, reset failures | N/A | No |
| 400 | Bad Request | Treat as 429 (provider may be rejecting malformed request) | 30s | No |
| 401 | Unauthorized | Set `auth_failed`, notify admin | 24h | **Yes** |
| 403 | Forbidden | Set `auth_failed`, notify admin | 24h | **Yes** |
| 429 | Too Many Requests | Parse `Retry-After`, else default | Per provider | No (unless 3+ consecutive) |
| 500 | Internal Server Error | Cooldown 2s | 2s | No |
| 502/503/504 | Gateway/Upstream Error | Cooldown 5s | 5s | No |
| Network error | Connection refused/timeout | Cooldown 5s | 5s | No |

---

## 12. What's Left to the Builder

- Implement `ProviderState` struct and CRUD in `internal/db/queries.go`.
- Implement `GetProviderState`, `UpdateProviderStateAfterSuccess`, `UpdateProviderStateAfterFailure` in `internal/db/queries.go`.
- Implement `ProviderStateManager` in `internal/scanner/scanner.go` or new file `internal/scanner/provider_state.go`.
- Integrate provider state checks into `Enrich` chain in `internal/metadata/enricher.go`.
- Add `GET /api/v1/provider-states` endpoint in `internal/api/v1/handlers.go`.
- Implement test-call logic per provider (cheapest endpoint).
- Add admin notification logging to `scan_logs` table.
- Write unit tests for provider state transitions.
- Add integration test for cover endpoint fix (already fixed in handlers.go).

---

## 13. Open Questions for Builder

1. Should `auth_failed` providers auto-reset after 24h, or require explicit admin action? (Recommended: auto-reset to `cooling_down` after 24h to allow key rotation without restart.)
2. Should test calls use the same enrichment logic (full metadata fetch) or a lightweight endpoint? (Recommended: lightweight endpoint to minimize provider load during recovery testing.)
3. What is the default cooldown for providers with no documented rate limit? (Recommended: 1 second base, exponential backoff on consecutive failures.)

---

*Ready for builder check.*