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

**Decision**: TMDB API Key: `38fcffcad4536d1975bcc7a1c09ac678`; Read Access Token: `eyJhbGciOiJIUzI1NiJ9...` (v2, not v1).

**Rationale**: TMDB is the primary (free) metadata provider. The read access token enables v4 API which has better rate limits and is the recommended modern auth method.

**Date**: 2026-12-02

## 6. OMDB Multi-Key Rotation

**Decision**: OMDB API keys: `863e400a` and `5bf10049`. Rotation on 401/403/rate-limit responses.

**Rationale**: OMDB has strict rate limits. Multi-key rotation prevents total provider failure when one key is exhausted.

**Date**: 2026-12-02

## 7. Trakt & Simkl Credentials

**Decision**: Trakt Client ID: `KIXsCvEEDbvrb1EWWRLucvK1lIjxJ1yzz0B6ZR5CB9o`; Client Secret: `simkl_cs_nKHDfIC1zRZKWkTtMu9Z2P3CsKVO2NmVbm` (shared with Simkl).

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

**Decision**: Credentials: `reader` / `WhiteSnake8587` (read only). Roots: `smb://synology4.local/data18/Филмови` + `smb://synology2.local/data/Филмови` (Cyrillic).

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
