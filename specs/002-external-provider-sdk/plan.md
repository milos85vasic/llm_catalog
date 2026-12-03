# Implementation Plan: External Provider SDK and Runtime Loading

**Spec**: `specs/002-external-provider-sdk/spec.md` · **Created**: 2026-12-03

## Summary

Make `pkg/plugin` usable: load external providers from configuration at startup, expose
scaffolding and verification commands so a third party can build one without reading Go, ship a
non-Go reference provider, and document the protocol so the conformance suite can be satisfied
from the document alone.

No new enrichment capability. No change to built-in behaviour.

## Technical Context

**Language**: Go 1.26 (catalogue, scaffold/verify); Python 3 standard library only (reference
provider — no third-party dependency, so CI cannot break on a package index)
**Dependencies**: none added to the catalogue module
**Storage**: unchanged (external provider config is operator config, not database)
**Testing**: `go test -race`; subprocess conformance; live verification against a running service
**Constraints**: no placeholders in production code; startup must not block on a dead provider;
Unix sockets only

## Constitution Check

| Principle | Assessment |
|---|---|
| I. Contract First | This is the seam's completion: implementations can now be supplied from outside. PASS |
| II. No Placeholders | Scaffolded skeletons must run and pass conformance as generated — not `TODO` bodies. PASS |
| III. Honest Data | External results pass the same acceptance rules; a dead provider is unusable, not "healthy". PASS |
| IV. Evidence Over Assertion | SC-001/SC-002 require a live catalogue call and the provider's own received requests. PASS |
| V. Root Cause | The gap was verified by showing nothing imports `pkg/plugin` and no config section exists. PASS |
| VI. Local First | Sockets on loopback; nothing new stored outside the configured base dir. PASS |
| VII. Additive Evolution | New optional config section; absent means today's behaviour exactly. PASS |
| VIII. Deterministic Before Generative | Priority ordering unchanged. PASS |

## Design Decisions

- **D1 — Registration happens at startup, from configuration.** The registry is already built in
  one place (`internal/providerruntime`), so external providers join there and inherit priority,
  enable/disable and health for free rather than growing a parallel code path.
- **D2 — A dead provider is registered as unusable, not skipped.** Skipping hides a
  misconfiguration; an entry with a reason is actionable. It is also what makes SC-004 testable.
- **D3 — `describe` is fetched at startup; capabilities come from the manifest.** The catalogue
  must know what a provider can do before choosing it, and asking per-call would put a round
  trip on the hot path.
- **D4 — Scaffolding generates a *working* provider.** The generated skeleton answers
  `describe`, `health` and one capability, and passes `plugin verify` with no edits. A skeleton
  full of `TODO`s would fail Principle II and teach the wrong shape.
- **D5 — `plugin verify` reads the socket, never the Go package.** The command exists for people
  who do not have this repository as a dependency; it must not require importing our internal
  conformance types.
- **D6 — Python reference provider uses the standard library only.** Proof of language
  independence must not depend on `pip install` succeeding in CI.
- **D7 — Protocol document is normative and complete.** It lists every method, every field, the
  framing limit, the error codes and the timeout expectation. SC-005 is the test: can it be
  implemented from the document alone?

## Project Structure

```
internal/config/            # external provider config section + validation
internal/providerruntime/   # connect, describe, validate, register, map health
cmd/catalog/plugin.go       # `catalog plugin scaffold|verify` (new file; dispatcher wired in main.go)
examples/providers/python/  # non-Go reference provider (stdlib only) + its conformance run
docs/providers/plugin-protocol.md   # normative protocol specification
scripts/ci-local.sh         # runs the Python provider conformance
```

## Phase 2 — Delivery order

1. Config schema + validation (blocking: everything reads it).
2. Runtime loading: connect, describe, validate, register, health, failure isolation.
3. CLI: `plugin verify`, `plugin scaffold`.
4. Protocol document.
5. Non-Go reference provider + CI wiring.
6. Live verification, full rescan, documentation sync.

## Risks

- **Startup blocking on a dead socket.** Mitigation: bounded connect and `describe` timeouts;
  failure becomes an unusable entry, and a test starts with an unreachable socket.
- **Scaffold output drifting from the protocol.** Mitigation: the generated provider is itself
  run through `plugin verify` in CI.
- **Duplicate ids between built-in and external.** Mitigation: registry already refuses
  duplicates; the loader must surface that error rather than swallowing it.

## Definition of Done

SC-001…SC-008 each demonstrated with fresh command output; CI green including the Python
provider; full rescan clean; docs in sync.
