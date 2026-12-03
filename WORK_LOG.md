# Work Log — llm-catalog Phase 1 (Continuing)

## 2026-12-03 — Session Continuing (Provider Cooldown & Retry System)

### Completed
- Implemented per-provider cooldown/retry system (DECISIONS.md #23)
- Created internal/db/provider_state.go with ProviderStateManager:
  - ProviderState struct with state (healthy/cooling_down/testing/auth_failed), cooldown_until, consecutive_failures, retry_count
  - ProviderState constants: per-provider base cooldown (TMDB/OMDB/Fanart.tv/Watchmode/Trakt/Simkl: 1s; FCM Router LLM: 5s)
  - MaxCooldownSeconds = 300 (5 minutes cap)
  - EnsureTables() creates provider_state and provider_events tables
  - GetProviderState() returns current state or creates healthy default
  - UpdateProviderStateAfterSuccess() resets to healthy on success
  - UpdateProviderStateAfterFailure() applies exponential backoff cooldown, handles 401/403 as auth_failed
  - CanAttemptTestCall() checks if cooldown expired for test call
  - UpdateProviderStateAfterTestCall() handles test call success/failure with retry logic
  - RecordProviderEvent() audits all state transitions to provider_events table
  - notifyAdminIfNeeded() notifies admin on 3+ consecutive failures
- Integrated provider state checks into Enricher chain (internal/metadata/enricher.go):
  - Each provider (TMDB, Watchmode, Trakt, Simkl, OMDB, LLM) checked via IsProviderReady() before call
  - Success recorded via UpdateProviderStateAfterSuccess()
  - Failure recorded via UpdateProviderStateAfterFailure() with error code extraction
  - extractErrorCode() helper parses HTTP status codes from error messages
- Wired ProviderStateManager into CLI (cmd/catalog/main.go):
  - Create psm via db.NewProviderStateManager(database)
  - Call psm.EnsureTables() to create tables
  - Pass psm to NewEnricher()
- Updated DECISIONS.md with decision #23
- Updated WORK_LOG.md with this session

### Next Steps
- Add GET /api/v1/provider-states endpoint to API server for admin monitoring
- Add provider state dashboard/monitoring page
- Consider adding per-endpoint (not just per-provider) rate limiting
- Add Prometheus metrics for provider health

### Credentials
- SMB roots: smb://synology4.local/data18/Филмови + smb://synology2.local/data/Филмови
- SMB creds: reader / <REDACTED_SMB_PASSWORD> (read only)

### Status
- Live scan complete: 847 movies initially, now 872 after rescan picked up more
- 874 versions, 349 subtitles, 874 scan states
- 481/872 movies enriched with TMDB metadata (55%)
- 382 versions still pending enrichment (movies without TMDB match)
- All 64 tests pass across 13 packages
- All builds clean

### Integrations Completed
- Trakt.tv API keys added to config.yaml (client_id + client_secret)
- Simkl API keys added to config.yaml (client_id + client_secret)
- Simkl added to enrichment chain in enricher.go (after Trakt, before artwork)
- config.yaml.example updated with Simkl section
- README updated: Trakt/Simkl now configured and integrated
- Fanart.tv and Watchmode still need API keys

### Fixes Applied
- processing_status='complete' now set after successful scan (fixes incremental rescans)
- Parser fixes: GOPI/SAHI release groups, context-aware digit restoration
- SQLite 'cast' reserved word quoted in queries
- NULL handling for analyzed_at in API responses
- OMDB API keys added (<REDACTED_OMDB_KEY_1>, <REDACTED_OMDB_KEY_2>)

### In Progress
- Rescan running (PID 478048 was killed, need to restart)
- 382 versions pending enrichment need re-scan with fixed parser + Trakt/Simkl

### Credentials
- SMB roots: `smb://synology4.local/data18/Филмови` + `smb://synology2.local/data/Филмови`
- SMB creds: `reader` / `<REDACTED_SMB_PASSWORD>` (read only)
