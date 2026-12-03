# Decision Log — llm-catalog

This document records key architectural and implementation decisions made during development of the llm-catalog Phase 1 movie cataloguing utility.

## 1. Single Go Binary + Bash Wrapper

**Decision**: All code in Go; `catalog-scan` bash script is a thin wrapper calling the Go binary.

**Rationale**: The constraint requires "all Go" for the codebase. A single binary with subcommands (`scan`, `rescan`, `reset-db`, `status`, `version`) is simpler than multiple binaries. The bash wrapper handles auto-building and argument passthrough.

**Date**: 2026-12-02

## 2. SQLite with WAL Mode

**Decision**: SQLite database with WAL (Write-Ahead Logging) mode; single-writer mutex; short transactions for concurrency safety.

**Rationale**: SQLite is embedded (no external DB server needed), WAL mode enables concurrent reads while writing, and it's sufficient for a single-user movie catalog. Single-writer pattern avoids corruption.

**Date**: 2026-12-02

## 3. Root Division for Parallel Scanning

**Decision**: Split each SMB root into subtrees at `root_division_depth`, assign one subtree per worker.

**Rationale**: Enables parallel scanning of millions of titles across SMB shares. Workers operate on disjoint directory trees, eliminating lock contention.

**Date**: 2026-12-02

## 4. LLM Gating

**Decision**: LLM invoked only when deterministic detection (filename parser + OpenCV cross-check) fails. Sequential execution with mutex; fallback by quality score. `timeout_seconds: 8`, `max_retries: 0`.

**Rationale**: LLM calls are expensive and slow. Restricting to ambiguous cases minimizes cost and latency. Sequential execution prevents rate-limit explosions. Fallback by quality score ensures best available provider is used.

**Date**: 2026-12-02

## 5. TMDB API Key & Read Access Token

**Decision**: TMDB API Key: `<REDACTED_TMDB_API_KEY>`; Read Access Token: `<REDACTED_TMDB_READ_TOKEN>` (v2, not v1).

**Rationale**: TMDB is the primary (free) metadata provider. The read access token enables v4 API which has better rate limits and is the recommended modern auth method.

**Date**: 2026-12-02

## 6. OMDB Multi-Key Rotation

**Decision**: OMDB API keys: `<REDACTED_OMDB_KEY_1>` and `<REDACTED_OMDB_KEY_2>`. Rotation on 401/403/rate-limit responses.

**Rationale**: OMDB has strict rate limits. Multi-key rotation prevents total provider failure when one key is exhausted.

**Date**: 2026-12-02

## 7. Trakt & Simkl Credentials

**Decision**: Trakt Client ID: `<REDACTED_TRAKT_CLIENT_ID>`; Client Secret: `<REDACTED_TRAKT_CLIENT_SECRET>` (shared with Simkl).

**Rationale**: Trakt provides community ratings and social data; Simkl provides multi-media tracking. Shared secret simplifies credential management.

**Date**: 2026-12-02

## 8. go-smb2 v1.1.0 for SMB Access

**Decision**: Use `github.com/hirochachacha/go-smb2 v1.1.0` for real SMB2 implementation. `NTLMInitiator` uses `User`/`Password`/`Domain`/`Workstation`; `Dialer.Dial` takes `net.Conn`.

**Rationale**: go-smb2 is the mature Go SMB2 client library. NTLM auth is required for Synology NAS access.

**Date**: 2026-12-02

## 9. SHA256 for File Fingerprinting

**Decision**: SHA256 (not MD5) for file fingerprinting.

**Rationale**: SHA256 provides stronger collision resistance for detecting changed files. Performance is acceptable for the expected file sizes.

**Date**: 2026-12-02

## 10. Cover Size `original`

**Decision**: TMDB `original` poster size downloaded at full resolution (2000x3000+) for 4k/8k suitability. Clients resize/cache.

**Rationale**: Original resolution covers are future-proof for high-DPI displays. Clients can downscale as needed; upscaling from smaller sources is not possible.

**Date**: 2026-12-02

## 11. Transaction Atomicity

**Decision**: Single SQLite `BEGIN...COMMIT` wrapping movie upsert + version insert + subtitle insert + asset tracking + scan state.

**Rationale**: Ensures all-or-nothing writes. Prevents partial catalog state from crashes or errors during processing.

**Date**: 2026-12-02

## 12. `*int` Pointers for ExecutionConfig

**Decision**: `TimeoutSeconds` and `MaxRetries` changed to `*int` with `new(int)` heap allocation.

**Rationale**: Explicit zero values (e.g., timeout=0 meaning "no timeout") must be distinguishable from unset values. Pointers enable this distinction.

**Date**: 2026-12-02

## 13. Enrichment Chain Order

**Decision**: TMDB → OMDB → Fanart.tv → Watchmode → Trakt → Simkl → LLM (only on ambiguous <0.85 confidence).

**Rationale**: TMDB is primary (free, comprehensive). OMDB adds secondary validation. Fanart.tv provides artwork. Watchmode adds streaming availability. Trakt/Simkl add community data. LLM is the expensive fallback.

**Date**: 2026-12-02

## 14. Processing Status Tracking

**Decision**: `processing_status` column on `movie_versions`; re-scan re-processes items where status != "complete".

**Rationale**: Enables incremental scanning — only new or changed titles are processed. Failed items can be retried without re-scanning the entire library.

**Date**: 2026-12-02

## 15. Individual Movie Re-processing

**Decision**: `POST /api/v1/movies/{id}/reprocess` resets processing status to `pending`.

**Rationale**: Allows manual re-processing of specific movies without affecting the rest of the catalog.

**Date**: 2026-12-02

## 16. Multi-Key Rotation

**Decision**: OMDB, Watchmode, Trakt rotate keys on 401/403/rate-limit.

**Rationale**: Prevents provider exhaustion from taking down the entire enrichment chain.

**Date**: 2026-12-02

## 17. Config Files Git-Ignored with Example Templates

**Decision**: `config.yaml` and `llm.yaml` are git-ignored; committed `.example` templates provide complete configuration reference.

**Rationale**: Prevents accidental commits of API keys and credentials while providing clear setup instructions.

**Date**: 2026-12-02

## 18. Assets Git-Versioned

**Decision**: Covers, thumbnails, and frames stored under `assets/` and git-versioned.

**Rationale**: Assets are part of the catalog output and should be tracked alongside the database for reproducibility.

**Date**: 2026-12-02

## 19. No Unknown/Null/Empty/Zero Values

**Decision**: Validation at write time rejects unknown/null/empty/zero values for mandatory fields.

**Rationale**: Data quality is critical for a catalog. Rejecting bad data at write time prevents downstream issues.

**Date**: 2026-12-02

## 20. Endpoints Can Only Be Disabled, Never Removed

**Decision**: Endpoints can be disabled (skipped during scan) but never removed from config or DB. Existing data preserved.

**Rationale**: Prevents data loss when reorganizing scan targets. Disabled endpoints' data remains queryable.

**Date**: 2026-12-02

## 21. SMB Credentials

**Decision**: Credentials: `reader` / `<REDACTED_SMB_PASSWORD>` (read only). Roots: `smb://synology4.local/data18/Филмови` + `smb://synology2.local/data/Филмови` (Cyrillic).

**Rationale**: Read-only credentials prevent accidental modification of source media. Both SMB endpoints must be scanned.

**Date**: 2026-12-02

## 22. No VPN Required

**Decision**: No VPN interfaces found (only ethernet). SMB connectivity verified directly to both Synology NAS devices.

**Rationale**: Direct LAN access to SMB shares works without VPN.

**Date**: 2026-12-02

## 23. Provider Cooldown & Retry System

**Decision**: Per-provider state machine with test-and-recover protocol for handling rate limits (429), auth errors (401/403), and server errors (5xx). Each provider tracks state (healthy/cooling_down/testing/auth_failed), cooldown_until, consecutive_failures, and retry_count. After cooldown expires, a test call verifies recovery before re-enabling. Test calls retry 2-3 times with exponential backoff. Auth errors (401/403) transition to auth_failed state requiring manual admin intervention. Provider state persisted in SQLite (provider_state table) with audit trail in provider_events table.

**Rationale**: Prevents hammering rate-limited providers, enables graceful degradation when providers are temporarily unavailable, ensures admin is notified of credential issues, and provides deterministic retry behavior based on provider-specific cooldown defaults (TMDB/OMDB/Fanart.tv/Watchmode/Trakt/Simkl: 1s base; FCM Router LLM: 5s base). Max cooldown capped at 300 seconds (5 minutes) with exponential backoff on consecutive failures.

**Date**: 2026-12-03

## 24. Tiered enrichment acceptance

**Decision**: Accept an enriched result when it has a real title, a plausible year, a
plot and at least one external identifier (TMDB id OR IMDb id). Use the strict field
set only to decide `complete` vs `partial`.

**Rationale**: The single strict gate required `TMDBID > 0` plus an original-size TMDB
poster, cast, genres and runtime — fields no other provider can supply. That made the
OMDB fallback rung unreachable: every OMDB-only result "failed validation" and was
discarded, so a TMDB outage could never be covered. Honest partial rows are more
useful than nothing, and the schema already models partial enrichment.

**Date**: 2026-12-03

## 25. "No match" is a healthy provider response

**Decision**: Distinguish not-found from provider failure with an `errNotFound`
sentinel. A provider that answers correctly with zero matches is recorded as
successful. OMDB `Response="False"` payloads are classified: `Movie not found!` and
`Incorrect IMDb ID.` are not-found; `Invalid API key!` and `Request limit reached!`
remain failures.

**Rationale**: Recording ordinary misses as failures accumulated
`consecutive_failures` until the health cooldown tripped, after which unrelated
titles were enriched with no provider attempt at all. Observed live: TMDB skipped
for four consecutive films because one obscure title was absent from its database.

**Date**: 2026-12-03

## 26. Terminal vs transient provider faults

**Decision**: `400/401/403/404/412/422` take a 24-hour cooldown (configuration or
credential faults that cannot self-heal mid-scan). Transient faults keep exponential
backoff capped at 300s, with the exponent capped at 20 to avoid shift overflow.

**Rationale**: A misconfigured endpoint was being retried on every file. Observed
live: watchmode 404 / trakt 404 / simkl 412 produced 20-28 consecutive failures each
while the providers returned nothing. They now fail once and leave the hot path.
The exponent cap prevents `1 << (n-1)` overflowing negative at n >= 64, which had put
`cooldown_until` in the past and created a retry storm.

**Date**: 2026-12-03

## 27. Rate limiter bucket of one

**Decision**: Size the token bucket to capacity 1 with one initial token, and hold the
lock across the pacing `Sleep`.

**Rationale**: `capacity` and the initial token count were both `rate`, so a fresh
limiter handed out `rate` requests (50 by default) instantly, producing a burst and
429s at the start of every parallel scan. A burst buys nothing against providers that
rate-limit. Holding the lock serialises callers so they queue rather than sleeping and
waking together. Note: the initial hypothesis (the unlock-around-Sleep alone) was
disproved by a failing test before the real cause was found.

**Date**: 2026-12-03

## 28. Version identity is (movie, file); re-processing replaces

**Decision**: One `movie_versions` row per `(movie_id, file_path)`, enforced by a
unique index. Phase 2 deletes any existing row for that file plus its dependants
before inserting; `Migrate` collapses historical duplicates keeping the row that owns
data.

**Rationale**: Investigation of 13 duplicate groups showed every pair was one
`pending` row with zero children plus one `complete` row owning everything, with the
same fingerprint — the signature of an interrupted scan whose phase 2 committed and
whose phase 3 never ran, then a reprocess that appended instead of replacing. The
review's re-tag hypothesis did not fit the evidence.

**Date**: 2026-12-03

## 29. Storage defaults to /mnt/DATA7TB

**Decision**: All at-scale storage is operator-configurable and defaults under
`/mnt/DATA7TB/llm_catalog` (`storage.base_dir`), with explicit component overrides
winning. Generated artwork and the catalogue database are git-ignored.

**Rationale**: The root filesystem reached 100% (1.8T, <1G free). Nothing large may be
written there. The repository must also stay free of obtained content, so assets are
never versioned; only `assets/.gitkeep` is.

**Date**: 2026-12-03
