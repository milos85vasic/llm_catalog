# Tasks: Pluggable Provider Architecture, Public API and SDK

**Spec**: `specs/001-provider-sdk-architecture/spec.md` · **Plan**: `plan.md`

Legend: `[T]` = must have a test · `[P]` = parallelisable with siblings in the same phase.

## Phase 1 — Contract layer (blocking root; all later phases depend on it)

- [x] T001 `[T]` Create `pkg/provider/provider.go`: `Kind`, `Capability`, `Identity`, `Health`,
      `Query`, `Candidate`, `Ref`, `Record`, and the capability interfaces. No I/O.
- [x] T002 `[T]` Create `pkg/provider/errors.go`: `ErrDuplicateProvider`, `ErrUnsupported`,
      `ErrProviderDisabled`, `ErrNotRegistered`; wrap-friendly, `errors.Is`-compatible.
- [x] T003 `[T]` Create `pkg/provider/registry.go`: `NewRegistry()`, `Register`, `List`,
      `Get`, `ByCapability`, `SetEnabled`, `SetPriority`, `Default()`.
      Validation: empty id, duplicate id, capability declared but not implemented → all rejected.
- [x] T004 `[T]` Ordering test: `ByCapability` is (priority asc, id asc); equal priorities are
      deterministic across repeated calls.
- [x] T005 `[T]` Concurrency test: `Register`/`SetEnabled`/`ByCapability` under `-race`.
- [x] T006 `[T]` Import-discipline test: fails if a non-`internal/providers` package imports a
      concrete provider package (SC-002).

## Phase 2 — Built-in adapters (parallel after Phase 1)

- [x] T010 `[P]` `[T]` `internal/providers/tmdb.go` — wraps the TMDB client; search + details + artwork.
- [x] T011 `[P]` `[T]` `internal/providers/omdb.go` — search + details; not-found maps to a
      healthy empty result, never a failure.
- [x] T012 `[P]` `[T]` `internal/providers/trakt.go` — availability capability.
- [x] T013 `[P]` `[T]` `internal/providers/watchmode.go` — availability capability.
- [x] T014 `[P]` `[T]` `internal/providers/simkl.go` — availability; registered **disabled**,
      `status_reason` surfaces the credential problem actionably.
- [x] T015 `[P]` `[T]` `internal/providers/fanart.go` — artwork capability.
- [x] T016 `[P]` `[T]` `internal/providers/llm.go` — chat capability; last rung by priority.
- [x] T017 `[T]` `internal/providers/register.go` — `DefaultRegistry()` wiring priorities from
      config; every built-in present exactly once (SC-001).
- [x] T018 `[T]` Rewire callers to resolve by capability; prove existing suite passes unmodified.
- [x] T019 `[T]` Priority-reorder test: changing priority changes selection order, no code change (SC-003).

## Phase 3 — Out-of-process plugin protocol (parallel after Phase 1)

- [x] T020 `[T]` `pkg/plugin/protocol.go` — v1 envelope, method names, error codes, 1 MiB line cap.
- [x] T021 `[T]` `pkg/plugin/client.go` — `provider.*` implementation over a Unix socket;
      unimplemented capabilities return `ErrUnsupported`; per-call timeout.
- [x] T022 `[T]` `pkg/plugin/server.go` — reference host implementing the protocol.
- [x] T023 `[T]` `pkg/plugin/conformance.go` — reusable suite: describe, health, search, details,
      malformed input, timeout, protocol violation.
- [x] T024 `[T]` Subprocess conformance test: reference provider started as a subprocess passes
      the whole suite (SC-004).
- [x] T025 `[T]` Isolation test: provider that hangs/violates protocol cannot fail the scan.

## Phase 4 — API surface (after Phase 1; parallel with 2 and 3)

- [x] T030 `[T]` Migration: `provider_settings(provider_id PK, enabled, priority, updated_at)`.
- [x] T031 `[T]` `internal/db` accessors for provider settings, idempotent upsert.
- [x] T032 `[T]` `GET /api/v1/providers` + `GET /api/v1/providers/:id`.
- [x] T033 `[T]` `PATCH /api/v1/providers/:id` (enabled, priority) with validation; persists.
- [x] T034 `[T]` Persistence-across-restart test.
- [x] T035 `[T]` Backward-compatibility test: existing `/api/v1/health` shape unchanged.

## Phase 5 — SDK (after Phase 4)

- [x] T040 `[T]` `pkg/sdk/client.go` — base URL, HTTP client, typed `APIError` (status + message).
- [x] T041 `[P]` `[T]` `pkg/sdk/movies.go` — list/filter/get, versions, reprocess.
- [x] T042 `[P]` `[T]` `pkg/sdk/providers.go` — list/get/update.
- [x] T043 `[P]` `[T]` `pkg/sdk/assets.go` — artwork URL + fetch.
- [x] T044 `[T]` SDK test per endpoint against `httptest`.
- [x] T045 `[T]` Stdlib-only dependency assertion for `pkg/sdk`.
- [x] T046 `[T]` Live smoke: every SDK method against the running service (SC-005).

## Phase 6 — Simkl (deferred, documented, bootable)

- [x] T050 `[T]` Documented local boot: `docs/providers/simkl.md` + `docker-compose.dev.yml`
      profile that can be started on demand.
- [x] T051 `[T]` Actionable `status_reason` verified live in `/api/v1/providers`.
- [x] T052 `[T]` Enable/disable Simkl end to end against the local service.

## Phase 7 — Verification and handover

- [x] T060 Full `scripts/ci-local.sh` green.
- [x] T061 `go test -race ./...` on every touched package.
- [x] T062 Live endpoint sweep of all routes including new ones.
- [x] T063 Full rescan of both SMB endpoints; integrity: 0 dup versions, 0 orphans,
      0 `total_versions` mismatches (SC-008).
- [x] T064 Documentation sync: README, docs/, DECISIONS.md, WORK_LOG.md, MASTER_TODO.md (SC-009).
- [x] T065 Commit + push; SuperSpec review pass.

## Dependencies

```
Phase 1 ──► Phase 2 ──┐
        ├─► Phase 3 ──┼─► Phase 7
        └─► Phase 4 ──► Phase 5 ──┘
                   └──► Phase 6
```
