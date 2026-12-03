# Feature Specification: External Provider SDK and Runtime Loading

**Feature Branch**: `002-external-provider-sdk`

**Created**: 2026-12-03

**Status**: Approved (autonomous mode — rationale in `DECISIONS.md`)

**Input**: Operator directive: "possibility of use of other ones implemented by the community
or us" — interfaces/abstractions, then APIs and SDKs, then a default implementation, then
community implementations.

## Context and the gap this closes

Feature 001 delivered the contract layer, the built-in adapters, a typed SDK for the HTTP API,
and an out-of-process provider protocol (`pkg/plugin`) with a conformance suite that passes
against a real subprocess.

What it did **not** deliver is the ability to *use* an external provider. Verified today:
nothing outside `pkg/plugin`'s own tests imports the package, and the configuration schema has
no section for external providers. Spec 001's FR-008 ("load external providers from
configuration") was specified and not implemented.

So the community leg is currently: a protocol that works, that no running catalogue can
consume, that no third party has a documented way to scaffold or verify, and that has only a
Go reference implementation — which does not demonstrate the language independence that was
the entire justification for a socket protocol.

This feature closes that gap. It adds no new provider capabilities; it makes the existing ones
usable from outside this repository.

## User Scenarios & Testing *(mandatory)*

### User Story 1 — An operator loads an external provider (Priority: P1)

An operator adds an external provider to configuration, restarts the catalogue, and sees it in
`GET /api/v1/providers` with `source: "external"`. It then participates in enrichment exactly
like a built-in: same priority ordering, same disable switch, same health reporting, same
acceptance rules.

**Why this priority**: Without this, everything else in this feature is unused machinery.

**Independent Test**: Configure a provider socket, start the service, read
`/api/v1/providers`, and confirm the entry, its declared capabilities, and its health. Then run
enrichment and confirm the provider is actually called.

**Acceptance Scenarios**:

1. **Given** a configured external provider whose socket is live, **When** the service starts,
   **Then** it appears in `/api/v1/providers` with `source: "external"`, the capabilities from
   its manifest, and a health state.
2. **Given** that provider is enabled, **When** enrichment runs, **Then** the provider receives
   requests and its results participate in the chain by priority.
3. **Given** an external provider is disabled through the API, **When** enrichment runs,
   **Then** it is not called.
4. **Given** a configured provider whose socket is missing, **When** the service starts,
   **Then** startup succeeds, the provider is listed as unusable with an actionable reason,
   and built-in providers are unaffected.
5. **Given** an external provider returns malformed data or dies mid-call, **When** enrichment
   runs, **Then** the fault is attributed to that provider, the scan completes, and no
   fabricated data reaches the catalogue.
6. **Given** two providers declare the same id, **When** the service starts, **Then**
   registration fails loudly and names both, rather than silently preferring one.

---

### User Story 2 — A third party ships a provider without reading this repository (Priority: P1)

An external author runs a scaffolding command, gets a working provider skeleton in their
language, implements one method, verifies it with a documented conformance runner, and
registers it. They never read Go source.

**Why this priority**: The directive's whole point is implementations "by the community or us".
An SDK that requires reading our source is not an SDK.

**Independent Test**: Follow the published protocol document from a clean directory; scaffold
a provider; run the conformance runner against it; it passes without consulting repository
code.

**Acceptance Scenarios**:

1. **Given** the protocol document, **When** a developer implements `describe` and `search`,
   **Then** the documented behaviour is sufficient to pass conformance without reading Go.
2. **Given** `catalog plugin scaffold <dir> --language python`, **When** it runs, **Then** it
   produces a runnable skeleton that passes `catalog plugin verify` unmodified.
3. **Given** a provider that implements only some capabilities, **When** conformance runs,
   **Then** it passes for the declared ones and reports the undeclared ones as not required.
4. **Given** a provider that violates the protocol (bad id echo, oversized line, unknown
   method), **When** conformance runs, **Then** it fails with the specific violation named.

---

### User Story 3 — A non-Go reference proves language independence (Priority: P2)

A working provider implemented in another language ships in this repository and is exercised by
CI, so "any language" is a demonstrated fact rather than a claim.

**Why this priority**: P2 because it validates the protocol's real purpose; the catalogue works
without it, but the community story is unproven without it.

**Independent Test**: Run the conformance suite against the non-Go provider in CI and against a
running catalogue.

**Acceptance Scenarios**:

1. **Given** the non-Go example provider, **When** CI runs, **Then** it starts and passes the
   same conformance suite the Go reference passes.
2. **Given** that provider is registered with a running catalogue, **When** a probe runs,
   **Then** results come back over the protocol from a non-Go process.

---

### Edge Cases

- Provider declares a capability but the manifest omits the method → rejected at load, not at
  first call.
- Provider socket exists but nothing is listening → unusable with a reason, startup unaffected.
- Provider takes longer than the configured timeout → that call fails, the provider's health
  degrades, the scan continues.
- Provider is configured twice under different ids with the same socket → both register; the
  protocol does not know about ids, the manifest does.
- Configuration lists a provider that was since removed → ignored with a log line, never a
  startup failure.
- External provider returns candidates that a built-in would have been refused → the same
  acceptance rules apply, so the catalogue stays honest.
- No external providers configured → nothing changes for existing deployments.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: Configuration MUST accept a list of external providers, each with an id, a socket
  path, an optional priority, and an optional enabled flag; absent configuration MUST leave
  behaviour exactly as today.
- **FR-002**: At startup the service MUST connect to each configured external provider, fetch
  its manifest, validate it, and register it with `source: "external"`.
- **FR-003**: A provider that cannot be reached or whose manifest is invalid MUST be reported
  as unusable with an actionable reason and MUST NOT prevent startup or affect other providers.
- **FR-004**: External providers MUST participate in capability selection, priority ordering,
  enable/disable, and health reporting identically to built-ins.
- **FR-005**: A CLI command MUST scaffold a runnable provider skeleton, in at least Go and
  Python, that passes conformance without modification.
- **FR-006**: A CLI command MUST verify a provider against the conformance suite by socket
  path, usable without this repository's Go packages.
- **FR-007**: A protocol specification document MUST be complete enough to implement a provider
  from scratch: envelope, methods, payloads, error codes, framing limits, and timeout
  expectations.
- **FR-008**: A non-Go reference provider MUST ship in this repository and be exercised by the
  local CI.
- **FR-009**: Duplicate provider ids, across built-in and external, MUST fail registration
  loudly rather than being resolved silently.
- **FR-010**: Documentation MUST state which provider kinds are implemented and which are
  refused, so an author is not left guessing.
- **FR-011**: Simkl's deferred completion MUST remain documented as deferred; this feature MUST
  NOT claim live Simkl success.

### Non-Functional Requirements

- **NFR-001**: A misbehaving external provider MUST NOT stall a scan beyond its configured
  timeout.
- **NFR-002**: Startup time MUST NOT depend on a forked process that never answers; connection
  attempts are bounded.
- **NFR-003**: No placeholder, stub, or fabricated response in production code.
- **NFR-004**: The protocol version is explicit in every message; an unknown version is
  rejected with a specific error.
- **NFR-005**: Concurrency safety proven by `-race` tests, as elsewhere in this codebase.

### Key Entities

- **External provider registration**: id, socket path, priority, enabled flag, manifest.
- **Manifest**: the provider's self-description — id, name, version, kind, capabilities,
  protocol version.
- **Scaffold**: generated skeleton source plus the minimal glue to answer the protocol.
- **Conformance run**: the set of checks a provider must pass, reported per check.

## Out of Scope

- New enrichment capabilities or new built-in providers.
- Network-exposed plugins (TLS, auth, remote hosts). Socket-local only.
- Phase 2 client applications.
- Completing Simkl against the live service (still operator-blocked).
- Provider hot-reload without restart (explicitly deferred; documented as such).

## Success Criteria *(mandatory)*

- **SC-001**: A configured external provider appears in `GET /api/v1/providers` with
  `source: "external"` and its manifest capabilities — verified live, not in a mock.
- **SC-002**: That provider is observably called during enrichment, proven by its own received
  requests during a live run.
- **SC-003**: `catalog plugin verify --socket <path>` passes for both the Go and the non-Go
  reference provider, and fails with a named violation for a deliberately broken one.
- **SC-004**: A missing or dead provider leaves startup successful and built-ins unaffected —
  demonstrated by starting with an unreachable socket.
- **SC-005**: A developer can implement a provider from `docs/providers/plugin-protocol.md`
  alone; assessed by whether the document contains every field, method, error and limit the
  conformance suite exercises.
- **SC-006**: Disabling an external provider through the API stops it being called.
- **SC-007**: Full local CI green, `go test -race` clean, and a full rescan of both SMB
  endpoints with integrity intact (0 duplicate versions, 0 orphans, 0 `total_versions`
  mismatches).
- **SC-008**: All documentation in sync — README, `docs/`, `DECISIONS.md`, `WORK_LOG.md`,
  `MASTER_TODO.md`, and the feature's own `progress.yml`.

## Assumptions

- Operators run providers on the same host, reachable by Unix socket.
- The existing conformance suite is the contract; this feature exposes it rather than replacing
  it.
- Built-in provider behaviour is the regression baseline and must not change.
