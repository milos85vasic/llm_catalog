# Implementation Plan: Pluggable Provider Architecture, Public API and SDK

**Spec**: `specs/001-provider-sdk-architecture/spec.md`
**Branch**: `001-provider-sdk-architecture`
**Created**: 2026-12-03

## Summary

Introduce a contract layer (`pkg/provider`), re-express the seven existing integrations as
implementations of it (`internal/providers`), make the enricher resolve providers by
capability and priority instead of by name, expose provider state through the HTTP API,
add an out-of-process plugin protocol (`pkg/plugin`) so third parties can ship providers in
any language, and ship a Go SDK (`pkg/sdk`) that covers every endpoint.

Behaviour of the enrichment pipeline must not change. The existing test suite is the
regression oracle.

## Technical Context

**Language/Version**: Go 1.26.0
**Primary Dependencies**: standard library, `gin-gonic`, `hirochachacha/go-smb2`, `modernc.org/sqlite` (already present)
**Storage**: SQLite (WAL) at `/mnt/DATA7TB/llm_catalog/data/movie_catalog.sqlite`
**Testing**: `go test -race`; conformance suite for external providers; live smoke tests
**Target Platform**: Linux (single-tenant host)
**Project Type**: single binary + library packages
**Performance Goals**: registry resolution O(n), n < 50, no I/O on the hot path
**Constraints**: no placeholders in production code; no new secrets/artifacts in VCS; existing
API responses backward compatible; storage stays off `/`
**Scale/Scope**: ~7 built-in providers, unbounded external providers, ~13 API endpoints

## Constitution Check

| Principle | Assessment |
|---|---|
| I. Contract First | This feature *is* the principle. Contracts → API → SDK → default impl → seam. PASS |
| II. No Placeholders | No stub implementations are introduced; every adapter delegates to the real client. PASS |
| III. Honest Data | Provider acceptance rules are applied uniformly to built-in and external results. PASS |
| IV. Evidence Over Assertion | Live smoke tests and a real rescan are success criteria, not optional extras. PASS |
| V. Systematic Root Cause | Migration keeps existing client code; no behaviour is "fixed" opportunistically. PASS |
| VI. Local First | No new storage outside DATA7TB; nothing generated enters VCS. PASS |
| VII. Additive Evolution | New endpoints and new nullable columns only; existing responses unchanged. PASS |
| VIII. Deterministic Before Generative | Provider selection stays priority-ordered; LLM remains the last rung. PASS |

No violations requiring justification.

## Design Decisions

- **D1 — Adapters, not rewrites.** Each existing `internal/metadata` client is *wrapped*, not
  modified. The wrapper owns identity, capabilities and health mapping; the client keeps its
  HTTP logic and its tests. This keeps the regression surface at zero and makes the migration
  reviewable.
- **D2 — Capability-based selection.** Callers ask the registry for "providers that can
  search metadata", never for "TMDB". Priority is configuration, tie-broken by provider id so
  runs are byte-reproducible.
- **D3 — Persistence in a new table.** `provider_settings(provider_id, enabled, priority,
  updated_at)` is additive. The existing `provider_state` (health/cooldown) is untouched, so
  nothing about the cooldown machinery has to be re-verified.
- **D4 — Out-of-process protocol is newline-delimited JSON over a Unix socket.** Chosen over
  gRPC/HTTP because it needs no dependencies, no port arbitration, and no TLS story on a
  single-tenant host, while remaining implementable from any language in ~40 lines.
- **D5 — External providers are remote implementations of the same interfaces.** One adapter
  type (`plugin.Client`) implements every capability interface and returns
  "unsupported" for capabilities the manifest does not declare, so the registry's validation
  is identical for built-in and external providers.
- **D6 — SDK depends only on stdlib + `pkg/provider`.** No gin, no internal packages. It is
  both a client and the executable specification of the HTTP contract.
- **D7 — Simkl ships registered and disabled.** Enabling it is an operator action, documented,
  with a local boot path. This is the honest expression of a deferred integration.

## Project Structure

```
pkg/
  provider/
    provider.go        # Identity, Kind, Capability, Health, Query, Candidate, Record
    registry.go        # Registry: Register/ByCapability/SetEnabled/List; validation
    errors.go          # typed errors (ErrDuplicate, ErrUnsupported, ErrDisabled)
    *_test.go
  plugin/
    protocol.go        # v1 message envelope, method names, error codes
    client.go          # external provider -> implements provider.* interfaces
    server.go          # reference host used by the conformance suite + local testing
    conformance.go     # reusable suite every external provider must pass
  sdk/
    client.go          # base client, error types
    movies.go versions.go providers.go assets.go health.go
    *_test.go
internal/
  providers/
    tmdb.go omdb.go trakt.go watchmode.go simkl.go fanart.go llm.go
    register.go        # DefaultRegistry(...) wiring, priorities from config
  metadata/            # unchanged clients (wrapped)
  scanner/             # resolve providers via registry
  api/v1/              # /providers endpoints
cmd/catalog/           # `providers list|enable|disable`, plugin host command
```

## Phase 0 — Research (resolved inline)

- **R1 Unix socket JSON-RPC framing.** Newline-delimited JSON with a 1 MiB per-line cap; large
  payloads (artwork) are not sent over the protocol, only references. Resolved: simplest
  framing that cannot desynchronise; a partial line is a protocol violation, not a retry.
- **R2 How to prove "no caller imports a concrete provider".** `go list -deps` is per-package
  and cannot express a negative rule. Resolved: an AST/import scan test over the source tree
  that fails when a non-`internal/providers`, non-test file imports a concrete provider
  package.
- **R3 Backward compatibility of `/api/v1/providers` vs existing `/api/v1/health`.** Health
  already reports provider state; the new endpoint must not change it. Resolved: `health`
  keeps its shape; `providers` is additive.
- **R4 Where priority lives.** Config lists `provider_priority`, DB stores runtime overrides.
  Resolved: DB override wins when present, config is the default — documented, and both
  reported by the API so the effective value is never ambiguous.

## Phase 1 — Design

### Provider contract (abridged)

```go
type Provider interface {
    Identity() Identity        // ID, Name, Version, Kind
    Capabilities() []Capability
    Health(ctx) Health          // State, Reason, RetryAfter
}
type SearchProvider interface { Provider; Search(ctx, Query) ([]Candidate, error) }
type DetailsProvider  interface { Provider; Details(ctx, Ref) (*Record, error) }
```

### Registry semantics

- `Register(p)` validates: non-empty id, declared capabilities all implemented, id unique.
  Violations are startup errors, not warnings.
- `ByCapability(c)` returns enabled providers sorted by (priority asc, id asc).
- `SetEnabled(id, bool)` persists via `provider_settings` and is reflected immediately.
- Disabled providers stay listed so operators can see what exists.

### External protocol v1

Request `{"protocol":"llm-catalog.provider.v1","id":1,"method":"search","params":{...}}`
Response `{"id":1,"result":{...}}` or `{"id":1,"error":{"code":"...","message":"..."}}`.
Methods: `describe`, `health`, `search`, `details`, `availability`, `artwork`.

### API additions (all additive)

- `GET /api/v1/providers`
- `GET /api/v1/providers/:id`
- `PATCH /api/v1/providers/:id` — `{"enabled": bool, "priority": int}`

## Phase 2 — Delivery order (dependency-correct)

1. `pkg/provider` contracts + registry (+ tests) — everything depends on it.
2. `internal/providers` adapters + default wiring (+ migration of callers).
3. `pkg/plugin` protocol/client/server/conformance (+ tests).
4. API endpoints + persistence of enable/priority (+ tests).
5. `pkg/sdk` (+ tests + live smoke).
6. Simkl documentation + local boot assets.
7. Full CI, live retest, full rescan, monitoring, documentation sync.

## Risks

- **Masking enrichment regressions while migrating.** Mitigation: adapters are wrappers with
  no behavioural logic; the existing 250+ tests must pass unmodified.
- **Registry becoming a god-object.** Mitigation: registry knows only identity, capabilities,
  priority, enablement — no domain logic.
- **External plugin protocol over-fitting to one implementation.** Mitigation: the reference
  server and the conformance suite are written against the protocol, not against an adapter
  internal.

## Definition of Done

Every Success Criterion SC-001…SC-009 demonstrated with fresh command output, all documentation
in sync, local CI green, live rescan clean, and the change committed and pushed.
