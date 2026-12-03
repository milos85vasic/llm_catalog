# Feature Specification: Machine-Readable API Contract with Drift Detection

**Feature Branch**: `003-machine-readable-api-contract`

**Created**: 2026-12-03

**Status**: Approved (autonomous mode — rationale in `DECISIONS.md`)

**Input**: Operator directive: "All this MUST go as part of proper API(s) and SDK(s)".

## Context and the gap this closes

The catalogue exposes 15 endpoints. Their contract exists in exactly two places: Go structs
inside `internal/api/v1`, and prose in `docs/api-integration.md`. There is no machine-readable
description — verified: no `openapi*` file, and no reference to "openapi" or "swagger" anywhere
in the repository.

Three consequences, all real today:

1. **Every non-Go SDK must be hand-written** and will drift, because there is nothing to
   generate it from. Feature 001's Go SDK is hand-written and duplicates the server's types for
   exactly this reason.
2. **A breaking change to the HTTP surface is undetectable.** Renaming a JSON field, changing a
   type from number to string, or dropping an endpoint compiles cleanly, passes every existing
   test, and breaks clients silently.
3. **"Documented" and "true" can differ.** Prose cannot be executed, so nothing proves the
   documentation still matches the server.

This feature makes the contract an executable artifact. It does not change any endpoint's
behaviour.

## User Scenarios & Testing *(mandatory)*

### User Story 1 — A consumer generates a client from the contract (Priority: P1)

A developer writing a client in another language reads the published contract, generates or
hand-writes a typed client, and calls every endpoint without consulting Go source or prose.

**Why this priority**: This is what "proper API" means for consumers; without it, SDKs are
bespoke and unverifiable.

**Independent Test**: Take the contract alone into an empty directory, generate a client with a
standard OpenAPI tool, and call the live catalogue successfully.

**Acceptance Scenarios**:

1. **Given** the contract file, **When** a developer opens it, **Then** all 15 documented
   endpoints appear with methods, paths, parameters, request bodies, response schemas and
   error responses.
2. **Given** the contract alone, **When** a client generator runs, **Then** the generated client
   can list movies, fetch one, and change a provider's state against a running service.
3. **Given** a response from the live service, **When** it is validated against the contract,
   **Then** it conforms — including the error shapes, not just the happy path.

---

### User Story 2 — A breaking change fails before release (Priority: P1)

A developer renames a JSON field or removes an endpoint. CI fails, naming the endpoint and the
field, before the change can be merged.

**Why this priority**: It is the entire point of having a contract rather than a document.

**Independent Test**: Introduce a deliberate breaking change in a scratch branch and confirm the
contract check fails with a specific message.

**Acceptance Scenarios**:

1. **Given** the contract and the router, **When** an endpoint exists in one but not the other,
   **Then** the check fails and names it.
2. **Given** the contract and a real response, **When** a declared field is missing or has a
   different type, **Then** the check fails and names the field and both types.
3. **Given** a compatible additive change (a new optional field), **When** the check runs,
   **Then** it passes, so the contract does not obstruct evolution.

---

### User Story 3 — The contract is proven, not aspirational (Priority: P2)

An operator or maintainer can tell whether the contract still describes the running service,
rather than trusting that it does.

**Why this priority**: A contract nobody verifies decays faster than prose, because it looks
authoritative while being wrong.

**Independent Test**: Run the verification against a live instance and see per-endpoint results.

**Acceptance Scenarios**:

1. **Given** a running service, **When** verification runs, **Then** every endpoint is
   exercised and its response validated against the contract.
2. **Given** a service whose handler was changed to emit a different shape, **When**
   verification runs, **Then** it fails and names the endpoint.
3. **Given** an endpoint that cannot be exercised safely (a mutation), **When** verification
   runs, **Then** its *shape* is validated without leaving a side effect, or it is explicitly
   listed as excluded with a reason — never silently skipped.

---

### Edge Cases

- Endpoints that return images rather than JSON (covers, artwork) → the contract declares the
  media types and the verification checks them as binary/content-type, not JSON.
- Endpoints returning 404/400 for bad input → those responses are in the contract too, since
  error shape is what clients branch on.
- Query parameters with server-enforced defaults and limits → documented, and verified that a
  documented default matches observed behaviour.
- Nullable fields → declared as nullable rather than optional-but-actually-absent, since the two
  mean different things to a generated client.
- The `skipped`/disabled concept on providers → represented explicitly, not as an omitted field.
- Endpoints added later → the drift check fails until they are described, which is the desired
  pressure.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: A single machine-readable OpenAPI contract MUST describe every public endpoint,
  including methods, paths, path and query parameters, request bodies, response schemas,
  declared status codes and error shapes.
- **FR-002**: The contract MUST be valid OpenAPI and MUST be validated as part of CI.
- **FR-003**: A check MUST fail when a route exists in the service's router but not in the
  contract, or in the contract but not in the router, naming the offending route.
- **FR-004**: A check MUST validate real responses against the contract for every endpoint,
  including at least one error response per endpoint that can produce one.
- **FR-005**: The contract MUST remain the source of truth for consumers: `docs/` MUST point at
  it rather than duplicating field tables that can drift.
- **FR-006**: The Go SDK MUST be checked against the contract, so the two cannot describe
  different APIs.
- **FR-007**: Additive, backward-compatible changes MUST NOT fail the checks.
- **FR-008**: Endpoints excluded from live verification (because they mutate or need expensive
  fixtures) MUST be listed explicitly with a reason; silent exclusion is a failure.
- **FR-009**: No new third-party dependency may be required by the running server; contract
  tooling is developer-time only.
- **FR-010**: The contract MUST document that Simkl is registered but disabled, and that its
  completion is deferred, so a generated client author is not misled.

### Non-Functional Requirements

- **NFR-001**: Contract validation and drift checks run locally in CI, consistent with this
  project's local-only CI policy.
- **NFR-002**: The checks MUST be fast enough to run on every change (target: under a minute
  excluding server startup).
- **NFR-003**: No placeholder or aspirational entries: every documented field must exist in the
  implementation.
- **NFR-004**: The contract MUST be deterministic — running the check twice produces the same
  result.

### Key Entities

- **Contract document**: the OpenAPI file that consumers read and tooling validates.
- **Route inventory**: the set of routes the router actually registers, extracted from code.
- **Response sample**: a real response captured from a live or test server, validated against
  the contract schema.

## Out of Scope

- Changing any endpoint's behaviour, field names or status codes.
- Generating SDKs for N languages (the contract makes this possible; doing it is separate work).
- Authentication or authorisation, which the service does not have.
- Feature 002's provider-SDK work, which is in flight; this feature must not conflict with it,
  and must describe its endpoints if they land first.

## Success Criteria *(mandatory)*

- **SC-001**: The contract file exists and covers every route the router registers — proven by
  the drift check passing, not by counting by hand.
- **SC-002**: A deliberately removed route and a deliberately renamed field each fail the checks
  with a message naming the route/field — demonstrated by actually making the change and
  observing the failure.
- **SC-003**: An additive optional field passes, demonstrated the same way.
- **SC-004**: A client generated from the contract alone can list movies, fetch one, and read
  providers against a running catalogue.
- **SC-005**: Every endpoint's live response validates, including at least one error response
  per endpoint that has one; anything excluded is listed with a reason.
- **SC-006**: `docs/` no longer duplicates a field table that can drift; it points at the
  contract.
- **SC-007**: Full local CI green, including the new checks, with no new runtime dependency.
- **SC-008**: Documentation synced: README, `docs/`, `DECISIONS.md`, `WORK_LOG.md`,
  `MASTER_TODO.md`, `progress.yml`.

## Assumptions

- The existing endpoints and their current shapes are correct; this feature describes what is,
  it does not redesign it.
- A standard OpenAPI validator and generator are available locally for verification; if a tool
  is missing, the check reports that explicitly rather than passing vacuously.
- Feature 002's endpoints, if they land during this work, are included.
