# LLM Catalog Constitution

Version 1.0.0. Ratified 2026-12-03. Derived from the decisions actually made and
paid for during Phase 1, not from aspiration.

## Core Principles

### I. Contract First, Implementation Last

Every capability is expressed, in this order: a stable Go interface in `pkg/`, then
the public HTTP API, then the SDK that wraps it, then a **default** implementation,
then the seam that lets another implementation — ours or the community's — replace it
without touching callers.

An abstraction with only one implementation and no seam is not a contract, it is a
guess. A seam with no default implementation is not shippable. Both are required.

Callers may depend on `pkg/` and the SDK. Callers may never depend on a concrete
provider package. If a provider must be named by a caller, the abstraction failed.

### II. No Placeholders in Production Code

Production code contains no mock, stub, fake, `not implemented`, or simulated
success. If a feature cannot be built for real, it is absent and documented as
absent — never faked. Mocks are permitted only inside `_test.go`.

This principle exists because a stub returning success once produced an empty
`assets` table for the entire catalogue while every test was green.

### III. Honest Data or No Data

Nothing is written to the catalogue unless it is real. No `year = 0`, no
`"Unknown"` titles, no empty-string sentinels, no invented dimensions. Absence is
represented as NULL and labelled as absence in the API.

A healthy negative answer ("this title is not in TMDB") is a success, not a
failure, and must not be recorded as provider ill health.

Upscaling is fabrication: covers are stored at the provider's `original` size and
clients resize. We do not invent detail we were not given.

### IV. Evidence Over Assertion

A claim of completion requires a fresh command whose output proves it. "It should
work", "tests pass" without the run, or "the fix is obvious" is not evidence.

Every fix lands with a named verification: a test that fails before and passes
after, or a live measurement before and after. A test that silently skips itself
proves nothing and must be rewritten to run.

### V. Systematic Root Cause, Never Symptom

Every defect is investigated to its cause before a patch. Two failed attempts is
the signal to stop guessing and observe the running system instead.

The first hypothesis is often wrong — that is expected and acceptable. Shipping a
patch for an unproven hypothesis is not. Where a previous fix "did nothing", the
suspect is duplicated logic on a different code path, and the duplicate must be
found rather than patched in parallel.

### VI. Local First, Root Filesystem Sacred

All at-scale storage — database, assets, caches, temporary files, build outputs —
lives on operator-configured volumes, never on `/`. The host root filesystem
reaching 100% once starved unrelated workloads; that must not recur.

CI runs locally on this host. No hosted-CI configuration is committed.

### VII. Additive Evolution

Endpoints and schema are extended, never removed. An endpoint may be disabled by
configuration while its data is preserved. Existing clients keep working across
changes; breaking a caller requires a versioned surface, not an edit.

### VIII. Deterministic Before Generative

Cheap deterministic paths run first: filename parsing, then exact provider lookup.
The LLM is invoked only when those fail, strictly sequentially, from a configurable
chain ordered by quality. Model calls are measured and accounted for, never
free-running.

## Operational Standards

- **Concurrency is bounded and crash-contained.** Worker pools have explicit limits;
  panics in a worker must not take down a scan; shared state is guarded, and guards
  are proven by a concurrency test rather than by inspection.
- **Secrets never enter version control.** Credentials live in ignored config; the
  tracked tree is scanned for literals before every release.
- **Generated artifacts never enter version control.** Assets, databases, binaries,
  and cache directories are ignored. Hand-written source — including the `catalog-scan`
  wrapper — is tracked.
- **Documentation is part of the change, not a follow-up.** A change is incomplete
  while any doc describes the old behaviour. `WORK_LOG.md`, `DECISIONS.md`,
  `MASTER_TODO.md`, `README.md`, and `docs/` move in the same commit as the code.

## Governance

The constitution outranks convenience. Where a request conflicts with it, the
conflict is reported and the principle is kept unless the operator explicitly,
in writing, amends the constitution.

Amendments are recorded with their rationale in `DECISIONS.md` and bump this
document's version. Every plan, task breakdown, and review checks the work
against these principles; a violation blocks handover.

Complexity must be justified against these principles rather than against effort:
a simpler surface that keeps the contracts satisfies them better than an elaborate
one that does not.
