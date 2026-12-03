# Feature Specification: Pluggable Provider Architecture, Public API and SDK

**Feature Branch**: `001-provider-sdk-architecture`

**Created**: 2026-12-03

**Status**: Approved (autonomous mode — rationale recorded in `DECISIONS.md` §30)

**Input**: Operator directive: "everything is implemented so we ALWAYS have interfaces and
abstractions → all this MUST go as part of proper API(s) and SDK(s) → then we have default
implementation → and possibility of use of other ones implemented by the community or us."

## Context

Phase 1 shipped six enrichment integrations (TMDB, OMDB, Trakt, Watchmode, Simkl, Fanart.tv)
plus an LLM path. Each is a concrete package reached by a concrete caller. There is no seam:
adding a seventh provider, or letting an operator replace TMDB with a drop-in alternative,
means editing the enricher and the fallback chain.

Two pressures make that untenable:

1. **Simkl is currently unusable** for reasons outside the code (the configured
   `client_id` is Trakt's; Simkl answers `client_id_failed`). It must remain a registered,
   documented, switchable provider rather than dead code to be rediscovered later.
2. **Community extension is a stated product goal.** A third party must be able to supply
   a provider without forking this repository, and must be able to do so in their own
   language.

The catalogue's existing guarantees are unchanged by this work: no fabricated data, no
placeholders in production code, existing API responses stay backward compatible.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - A provider is a registered, inspectable object (Priority: P1)

An operator asks the running service which enrichment sources exist, which are enabled,
which are healthy, and why a disabled one is disabled. Nothing about a provider is knowable
only by reading source code.

**Why this priority**: Without this, "pluggable" is a claim rather than an observable
property, and Simkl stays an invisible failure.

**Independent Test**: `GET /api/v1/providers` returns every registered provider with
`id`, `name`, `kind`, `capabilities`, `enabled`, `health`, `status_reason`, and
`implementation` (builtin or external). Toggling one changes subsequent enrichment without
a restart.

**Acceptance Scenarios**:

1. **Given** a running service, **When** `GET /api/v1/providers` is called, **Then** every
   built-in provider appears exactly once with a non-empty `id`, `kind`, and capabilities.
2. **Given** Simkl is registered but lacks a valid credential, **When** the provider list is
   read, **Then** Simkl appears with `enabled: false` and a `status_reason` naming the
   credential problem — never a bare `auth_failed` with no explanation.
3. **Given** a provider is disabled via `PATCH /api/v1/providers/{id}`, **When** a scan
   runs, **Then** that provider is not called and the response documents the change.
4. **Given** a provider is disabled, **When** the service restarts, **Then** the disabled
   state persists.

---

### User Story 2 - Callers depend on an abstraction, never a vendor (Priority: P1)

A developer adds a new provider, or swaps TMDB for a compatible alternative, without
editing the enricher, the fallback chain, or any caller.

**Why this priority**: This is the definition of the requested architecture. If callers
still name concrete packages, nothing has been achieved.

**Independent Test**: A compile-time assertion test proves no package under
`internal/metadata`'s call sites imports a concrete provider package; a second provider
registered under the same capability is selected by configuration alone, with no source
change.

**Acceptance Scenarios**:

1. **Given** the provider contracts in `pkg/provider`, **When** a caller requests enrichment,
   **Then** it selects providers by capability and priority from a registry, not by name.
2. **Given** two providers implement the same capability, **When** the operator reorders
   their priority, **Then** selection order changes with no code change.
3. **Given** a provider implementation is removed, **When** the project is built, **Then**
   only the registration site changes — callers compile untouched.

---

### User Story 3 - A third party ships a provider out-of-process (Priority: P2)

An external author writes a provider in any language, runs it as a local process, and
registers it with the catalogue. The service calls it through a documented protocol and
treats its results exactly like a built-in's.

**Why this priority**: Required for "implemented by the community or us", but the value is
realisable only once the in-process contracts (P1) exist.

**Independent Test**: The conformance suite runs against a reference external provider
started as a subprocess over a Unix socket; every conformance case passes, and results
appear in a real enrichment run.

**Acceptance Scenarios**:

1. **Given** an external provider registered by socket path, **When** the catalogue starts,
   **Then** it is listed with `implementation: "external"`.
2. **Given** the external provider answers a search, **When** a scan runs, **Then** its
   candidates participate in the fallback chain by priority like any built-in.
3. **Given** the external provider is unreachable or returns malformed data, **When** a scan
   runs, **Then** the failure is isolated to that provider, recorded as that provider's
   fault, and the scan completes.
4. **Given** a protocol-violating response, **When** it is received, **Then** it is rejected
   with a specific error and never written to the catalogue.

---

### User Story 4 - A public SDK makes the API usable without reading it (Priority: P2)

A Go developer imports the SDK, points it at a base URL, and lists, filters, fetches movies,
versions, assets, providers, and triggers a reprocess — with types, not hand-rolled HTTP.

**Why this priority**: An API nobody can call is not an API. The SDK is also the executable
documentation of the HTTP contract.

**Independent Test**: The SDK has a test per endpoint exercised against an in-process
server; a live smoke test runs every SDK method against the real running service.

**Acceptance Scenarios**:

1. **Given** a configured SDK client, **When** `Movies.List` is called, **Then** results are
   typed and every field the API returns is reachable without reflection.
2. **Given** the server returns 404/409/503, **When** an SDK call fails, **Then** it returns
   a typed error carrying the status code and server message.
3. **Given** the SDK is built, **When** it is imported by an external module, **Then** it
   depends only on the standard library and `pkg/` contracts.

---

### User Story 5 - Simkl is a documented, deferred, locally bootable provider (Priority: P3)

The operator can see exactly what Simkl needs, start a local Simkl-compatible service when
they want to exercise it, and enable it — with no code change and no fabricated data in the
meantime.

**Why this priority**: Explicitly deferred by the operator to a later stage, but it must be
covered by documentation and be bootable on demand rather than forgotten.

**Independent Test**: A developer follows the documented local-boot procedure; the provider
transitions to healthy against the local service; disabling it again returns the catalogue
to the current behaviour.

**Acceptance Scenarios**:

1. **Given** no valid Simkl credential, **When** the service runs, **Then** Simkl is
   registered, disabled, and its `status_reason` names `client_id_failed` and the fix.
2. **Given** the documented local-boot procedure is followed, **When** Simkl is enabled,
   **Then** it is called and its results participate in the fallback chain.
3. **Given** Simkl returns data, **When** it is merged, **Then** it obeys the same
   no-fabrication and acceptance rules as every other provider.

---

### Edge Cases

- Two providers claim the same `id` → registration fails loudly at startup, naming both.
- A provider advertises a capability it does not implement → rejected at registration.
- All providers for a capability disabled → enrichment reports "no provider available" and
  the movie stays `partial`; it does not silently appear complete.
- External provider hangs → call is bounded by a timeout, isolating the fault to it.
- External provider returns a movie with no identifier → rejected by the same acceptance
  rules applied to built-ins.
- Priority ties → deterministic ordering by provider id so runs are reproducible.
- Provider disabled mid-scan → in-flight calls finish; subsequent calls skip it.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: A package MUST define provider contracts: identity, kind, capability set,
  health, and the operations each capability implies.
- **FR-002**: A registry MUST hold providers, resolve them by capability and priority, and
  reject duplicate ids and unimplemented capabilities at registration time.
- **FR-003**: Every existing integration (TMDB, OMDB, Trakt, Watchmode, Simkl, Fanart.tv,
  LLM) MUST be re-expressed as a provider implementation behind those contracts, with
  **behaviour unchanged**, proven by the existing test suite.
- **FR-004**: Callers MUST select providers only through the registry. No caller may import
  a concrete provider package.
- **FR-005**: The registry MUST support enabling/disabling a provider at runtime and persist
  that choice across restarts.
- **FR-006**: The API MUST expose list, detail, and enable/disable for providers, and MUST
  expose each provider's health and a human-readable reason when it is not usable.
- **FR-007**: A documented out-of-process protocol MUST exist so providers can be implemented
  outside this repository and in any language.
- **FR-008**: The service MUST be able to load external providers from configuration
  (socket path or command), list them as `external`, and treat their results identically.
- **FR-009**: External provider failures and protocol violations MUST be isolated to that
  provider and MUST never corrupt catalogue data.
- **FR-010**: A Go SDK MUST wrap every public endpoint with typed requests, typed responses,
  and typed errors, depending only on the standard library.
- **FR-011**: The SDK MUST be verified against the live service, not only against mocks.
- **FR-012**: Simkl MUST remain registered, disabled-by-default without a valid credential,
  with an actionable `status_reason`, and documentation covering a local boot procedure.
- **FR-013**: Provider acceptance, no-fabrication, and "no-match is healthy" rules MUST
  apply uniformly to built-in and external providers.
- **FR-014**: Existing HTTP responses MUST remain backward compatible; new fields are additive.
- **FR-015**: Documentation — `README.md`, `docs/`, `DECISIONS.md`, `WORK_LOG.md`,
  `MASTER_TODO.md` — MUST describe the architecture as built, in the same change.

### Non-Functional Requirements

- **NFR-001**: Registration and resolution are O(n) over providers with n < 50; no I/O on
  the enrichment hot path beyond configured provider calls.
- **NFR-002**: Concurrency safety proven by `-race` tests, matching the existing standard.
- **NFR-003**: No placeholder, stub, or fake in production code (constitution II).
- **NFR-004**: An external provider that hangs or misbehaves cannot stall a scan beyond its
  configured timeout.
- **NFR-005**: Provider state changes remain serialised and atomic (existing guarantee).
- **NFR-006**: No new generated artifacts or secrets in version control.

### Key Entities

- **Provider**: a named, versioned source of enrichment with a kind, capability set,
  priority, enabled flag, health, and status reason.
- **Capability**: a unit of work a provider can perform (e.g. search, details, availability,
  artwork, chat).
- **Registration**: the binding of a provider implementation to the registry, built-in or
  external, carrying defaults and configuration.
- **Plugin manifest**: the externally declared description of an out-of-process provider —
  its id, kind, capabilities, protocol version, and endpoint.

## Out of Scope

- Completing Simkl integration against the real service (operator-deferred; requires a real
  Simkl app key). Registration, documentation, and local boot are in scope; live success
  against `api.simkl.com` is not claimed.
- Phase 2 client applications.
- Additional transport endpoints (FTP/NFS/HTTPS/WebDAV).
- Changing enrichment results or re-running enrichment for their own sake.

## Success Criteria *(mandatory)*

- **SC-001**: `GET /api/v1/providers` lists all seven built-ins plus any external providers,
  with health and actionable reasons; verified live.
- **SC-002**: An automated check proves no caller imports a concrete provider package.
- **SC-003**: Reordering provider priority by configuration changes selection order with no
  code change; verified by a test.
- **SC-004**: The external-provider conformance suite passes end to end against a subprocess
  provider, and its results appear in a real scan.
- **SC-005**: Every public endpoint is reachable through the SDK, proven by a live smoke test
  against the running service.
- **SC-006**: Simkl appears disabled with an actionable reason, and the documented local-boot
  procedure brings it to healthy.
- **SC-007**: The full existing test suite and local CI pass unchanged — enrichment behaviour
  did not regress.
- **SC-008**: A full rescan of both SMB endpoints completes with referential integrity
  intact (0 duplicate versions, 0 orphans, 0 `total_versions` mismatches).
- **SC-009**: Documentation matches the delivered code, verified by reading both.

## Assumptions

- The existing six integrations and their tests are the behavioural baseline; this feature
  moves code, it does not improve enrichment quality.
- External providers are local processes on the same host, reached over a Unix socket;
  network-exposed plugins are out of scope.
- The operator's network is single-tenant; provider credentials remain operator-supplied.
