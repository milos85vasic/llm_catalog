# Tasks: External Provider SDK and Runtime Loading

**Spec**: `specs/002-external-provider-sdk/spec.md` · **Plan**: `plan.md`

Legend: `[T]` requires a test · `[P]` parallelisable with siblings in the same phase.

## Phase 1 — Configuration (blocking root)

- [ ] T001 `[T]` `internal/config`: add an optional `external_providers` list — id, socket path,
      priority, enabled. Schema only; absent means today's behaviour exactly.
- [ ] T002 `[T]` Validation: reject an entry with no id or no socket; reject duplicate ids within
      the list; give each a sensible default priority.
- [ ] T003 `[T]` Test that a config without the section still loads identically (backward
      compatibility is the risk here, not the new field).

## Phase 2 — Runtime loading (after Phase 1)

- [ ] T010 `[T]` `internal/providerruntime`: for each configured external provider, dial the
      socket, call `describe`, and build a `plugin.Client`.
- [ ] T011 `[T]` Validate the manifest before registering: protocol version, non-empty id, and
      that every declared capability is actually implemented by the client.
- [ ] T012 `[T]` Register with `source = "external"`, honouring configured priority and the
      persisted enable/disable override.
- [ ] T013 `[T]` Failure isolation: unreachable socket or invalid manifest becomes an entry that
      reports unusable with an actionable reason; startup succeeds; built-ins unaffected.
- [ ] T014 `[T]` Bounded startup: dial and `describe` use a timeout, so a forked provider that
      never answers cannot hang startup.
- [ ] T015 `[T]` Duplicate id against a built-in fails loudly and names both sides.
- [ ] T016 `[T]` Test: service starts with an unreachable socket and `/providers` lists the
      entry as unusable.

## Phase 3 — CLI (parallel with Phase 2 after Phase 1)

- [ ] T020 `[T]` `catalog plugin verify --socket <path>`: run the conformance suite against a
      live socket by path, print per-check results, exit non-zero on any failure.
- [ ] T021 `[T]` `catalog plugin scaffold <dir> --language go|python`: generate a runnable
      skeleton.
- [ ] T022 `[T]` The generated Go skeleton builds and passes `plugin verify` unmodified.
- [ ] T023 `[T]` The generated Python skeleton runs and passes `plugin verify` unmodified.
- [ ] T024 `[T]` Scaffold refuses to overwrite a non-empty directory unless forced.
- [ ] T025 `[T]` `verify` reports a specific named violation for a deliberately broken provider.

## Phase 4 — Protocol document (parallel, independent)

- [ ] T030 `[T]` `docs/providers/plugin-protocol.md`: envelope, framing limit, every method with
      request/response payloads, every error code, timeout expectation, versioning rule.
- [ ] T031 `[T]` Completeness check: every field the conformance suite exercises appears in the
      document, and the document names nothing the protocol does not do.

## Phase 5 — Non-Go reference provider (parallel, independent)

- [ ] T040 `[T]` `examples/providers/python/`: a provider using only the Python standard library
      that answers `describe`, `health` and one capability over the socket.
- [ ] T041 `[T]` It passes the same conformance suite the Go reference passes.
- [ ] T042 `[T]` `scripts/ci-local.sh` starts it, verifies it, and fails CI if it does not pass.
- [ ] T043 `[T]` README for the example: how to run it and register it.

## Phase 6 — Verification and handover

- [ ] T050 Live: configure the external provider, start the service, confirm `source: "external"`
      in `/api/v1/providers`, and confirm it is called (SC-001, SC-002).
- [ ] T051 Live: disable it through the API and confirm it is no longer called (SC-006).
- [ ] T052 Live: start with an unreachable socket and confirm startup succeeds (SC-004).
- [ ] T053 `go test -race` across touched packages; full `scripts/ci-local.sh` green (SC-007).
- [ ] T054 Full rescan of both SMB endpoints; integrity: 0 duplicate versions, 0 orphans,
      0 `total_versions` mismatches.
- [ ] T055 Documentation sync: README, `docs/`, `DECISIONS.md`, `WORK_LOG.md`, `MASTER_TODO.md`,
      this feature's `progress.yml` (SC-008).

## Dependencies

```
Phase 1 ──┬─► Phase 2 ──┐
          ├─► Phase 3 ──┼─► Phase 6
          ├─► Phase 4 ──┤
          └─► Phase 5 ──┘
```
