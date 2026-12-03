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

**Rationale**: go-smb2 is the mature Go SMB2 client library. NTLM authentication is required by the SMB appliances targeted in development.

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

**Decision**: Each endpoint carries its own credentials, supplied in configuration. Operators use a
read-only account, and any number of endpoints may be configured: `smb://<host>/<share>/<movies-directory>`.

**Rationale**: Read-only credentials prevent accidental modification of source media. Endpoint
details belong to a deployment's configuration, not to this repository, so no host name, share path
or account appears here. Directory names may be non-ASCII; that is supported and tested.

**Date**: 2026-12-02

## 22. No VPN Required

**Decision**: SMB endpoints are reached over the local network; no VPN is involved.

**Rationale**: Direct LAN access to SMB shares works without a VPN, and adding one would be
unnecessary operational complexity for a single-tenant deployment.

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

## 30. Contract-first providers, with a registry as the only seam

**Decision**: Define provider contracts in a leaf package (`pkg/provider`: identity,
kind, capability set, health, and one interface per capability) and select
implementations only through `provider.Registry`. Callers ask for a capability, never
for a vendor; a caller may import `pkg/provider` and `pkg/sdk` and may not import a
concrete provider package.

**Rationale**: Before this, the enrichment chain named six vendors inline in eight
places. Adding, removing or reordering a source meant editing the chain and hoping no
call site was missed, and no one could answer "what providers does this build have?"
without reading source. A registry answers that from data. Putting the contracts in a
leaf package is what makes that answer usable from outside the module: `pkg/sdk` and a
plugin author can depend on it without inheriting `internal/`, gin, or SQLite.

**Date**: 2026-12-03

## 31. Adapters wrap the existing clients; they do not rewrite them

**Decision**: `internal/providers` wraps the clients already in `internal/metadata`
(tmdb, omdb, trakt, watchmode, simkl, fanart, llm). The adapters map types and nothing
else — no retry policy, no fallback decisions, no acceptance rules.

**Rationale**: The clients carry hard-won behaviour: not-found is a healthy answer,
terminal 4xx takes a 24-hour cooldown, the rate limiter paces at one request, Trakt
resolves a TMDB id through `/search/tmdb/{id}`, Watchmode needs two calls. Reimplementing
any of that behind a new interface would have silently discarded it, and the existing
tests would have kept passing because they exercise the old path. Wrapping means
enrichment behaviour is unchanged by construction: the chain calls the same clients it
called before, and the registry describes them rather than replacing them.

**Date**: 2026-12-03

## 32. Capability-based selection, ordered by priority then id

**Decision**: `Registry.ByCapability` returns only enabled providers, sorted by
`priority` ascending, then `id` ascending. The id tie-break is not cosmetic: it is part
of the selection contract.

**Rationale**: Selection has to be deterministic. Two providers at priority 40 would
otherwise be ordered by Go map iteration, so the same configuration could call them in
different orders on different runs — and the fallback chain's behaviour would differ
between a scan that enriched a title and one that re-enriched it. Ties now resolve the
same way everywhere. Defaults are constants in `internal/providers/register.go`
(tmdb 10 → llm 100) rather than a second priority list in `config.yaml`, so there is one
source of truth for "which provider runs first", with per-provider operator overrides
persisted separately.

**Date**: 2026-12-03

## 33. Out-of-process providers speak newline-delimited JSON over a Unix socket

**Decision**: Protocol v1 is one JSON object per line, request/response correlated by an
integer `id`, over a Unix domain socket. Not gRPC, not HTTP, no TLS, no port.

**Rationale**: The goal is that a third party can add a provider without forking this
repository, and that a plugin author does not need our module, our language, or our
dependency tree. JSON lines satisfy that in a few dozen lines of any language, and the
Unix socket gives filesystem permissions, no port arbitration, and no certificate story
on a single-tenant host. gRPC would have required protoc plus a generated-code
distribution problem for every implementer; HTTP would have meant picking a port,
binding a listener, and inventing an auth story we do not need. What the choice costs is
paid for explicitly: every line is capped at 1 MiB, every call has a timeout, a response
whose `id` does not match is a protocol violation with its own error type, and a
capability the manifest does not declare returns `ErrUnsupported` before any I/O. The
reusable conformance suite drives a real subprocess over a real socket, so "my plugin
works" is checkable rather than asserted.

**Date**: 2026-12-03

## 34. The SDK depends only on the standard library

**Decision**: `pkg/sdk` imports the standard library and nothing else. Its response types
are duplicated from `internal/api/v1` rather than shared.

**Rationale**: An SDK that imports the server would hand every consumer gin, SQLite and
this service's whole dependency graph, and a consumer that pins an older SDK would be
forced to upgrade the server framework with it. Duplicating the JSON shapes keeps the
client honest about what it actually depends on, and the cost — two copies that could
drift — is paid by tests that pin the wire contract and by `cmd/smoketest`, which runs
every SDK call against a live instance. `pkg/provider` is on the import allowlist rather
than used, so a future typed provider surface would not require relaxing the rule.
Non-2xx responses become `*sdk.APIError` with the status code exposed, so a caller
branches on 404 instead of matching message text, which matters because the service
deliberately returns generic messages for internal faults.

**Date**: 2026-12-03

## 35. Nullable `provider_settings` columns mean "no operator override"

**Decision**: `provider_settings(provider_id, enabled, priority, updated_at)` allows
`enabled` and `priority` to be NULL, and `NULL` means "the operator never set this
field". Writes are a single idempotent UPSERT whose `COALESCE(excluded.x, stored.x)`
clauses make a partial update actually partial.

**Rationale**: `enabled = 0` and "the operator never touched this provider" are
different facts that a `NOT NULL DEFAULT 0` column would conflate: every provider would
be disabled on first read, or a config default would be silently overridden by a row
nobody wrote. With NULLs, `Load` applies only the halves that were set and leaves the
registered default in place — so changing a default priority in code still reaches every
operator who never overrode it. A settings row with nothing to say is a no-op rather than
a row of defaults, for the same reason: writing it would claim a choice that was never
made.

**Date**: 2026-12-03

## 36. Simkl stays registered-disabled, and boots locally against a fixture

**Decision**: Simkl is registered with the other six providers but switched off
unconditionally, with a reason that names the setting to fix. Its integration is
verified against a local fixture (`tools/simklfixture` handlers, `cmd/devsimkl` process,
`docker-compose.dev.yml` profile `simkl-fixture`) instead of the live service.

**Rationale**: The blocking fact is a credential, not a code path: the live API answers
`{"error":"client_id_failed"}` because the configured Simkl key is byte-identical to
Trakt's — unrelated application keys. Omitting the provider would have hidden that;
guessing a key would have moved the failure to scan time. The fixture exists because the
alternative to a live test is no test, and an integration nobody can run rots silently.
It serves only the two endpoints the client calls, rejects a bad client id the same way
the live service does, and labels its records synthetic in their own text — so it can
prove request shape, redirect-id parsing, and not-found classification without ever being
mistaken for real metadata.

**Date**: 2026-12-03

## 37. One registry, bridged rather than duplicated

**Decision**: `internal/providerruntime.RegisterDefaults` builds the built-ins through
`providers.DefaultRegistry` and re-registers them, unchanged, into the caller's
store-backed registry. Both binaries use it, and `cmd/catalog` turns the registry into
the `ProviderEnabledFunc` the enricher consults before each provider call.

**Rationale**: Two owners had to be combined and neither could be changed to do it:
`internal/providers` owns adapter wiring (ids, priorities, the reason a dormant adapter
reports), while `pkg/provider` owns enablement and takes its store as a constructor
argument. The alternatives were worse: a registry built without a store reports success
for a setting it never saved, and two registries disagree about what is enabled. Reading
the built registry's views and re-registering them means what reaches the caller is
`DefaultRegistry`'s decision, never a second opinion. The enablement predicate is read on
every call rather than snapshotted, so `PATCH /api/v1/providers/{id}` or `catalog
providers disable <id>` changes the next movie with no restart, and a nil registry still
answers "enabled" so a command without a database keeps the old behaviour.

**Date**: 2026-12-03

## 38. External providers register at startup from configuration, not on demand

**Decision**: the service connects to every configured external provider at startup, fetches
its manifest with `describe`, validates it, and registers it with `source = "external"` in the
same registry the built-ins use.

**Rationale**: the registry already owns priority, enable/disable and health, so joining it at
startup makes an external provider inherit all three instead of growing a parallel code path
that would drift. Capabilities come from the manifest rather than being probed per call,
because capability selection happens before any call: the catalogue must know what a provider
can do in order to decide to talk to it at all, and a round trip per selection would put
network latency on the hot path.

**Rejected**: lazy registration on first use (failures then surface mid-scan instead of at
startup, exactly where they are most expensive to diagnose); a separate registry for external
providers (two registries disagree about what is enabled).

**Date**: 2026-12-03

## 39. A dead external provider is listed as unusable, never silently skipped

**Decision**: an unreachable socket, a manifest that never arrives, or an invalid manifest
produces a provider entry that reports itself unusable with a reason naming the socket and the
failure. Startup still succeeds and built-ins are unaffected.

**Rationale**: skipping a misconfigured provider makes it invisible — the operator sees a
provider list without the one they just configured and has no thread to pull. An entry that
says "socket /run/x.sock: connection refused" is a fix waiting to happen. It also makes the
failure isolation testable: SC-004 asserts that startup succeeds *and* that the entry exists.

**Date**: 2026-12-03

## 40. Scaffolds generate working providers, not TODO templates

**Decision**: `catalog plugin scaffold` emits a provider that answers `describe`, `health` and
one capability, and passes `plugin verify` with no edits.

**Rationale**: a skeleton full of `TODO`s violates the project's no-placeholder rule and, worse,
teaches the wrong shape: the first thing an author would have to do is work out what a valid
manifest looks like. A working provider is a smaller document than a spec and a better one,
because it can be run. CI treats the generated output as a test subject, so the scaffold cannot
silently rot away from the protocol.

**Date**: 2026-12-03

## 41. `plugin verify` talks to a socket, never imports our Go packages

**Decision**: verification is a CLI command that connects to a provider by socket path and runs
the conformance suite, rather than a Go library a plugin author is expected to import.

**Rationale**: the command exists for people who do not have this repository as a dependency —
that is the entire point of a language-independent protocol. A library-only entry point would
force a Python or Rust author to stand up a Go toolchain to check conformance, which is a
strange price for proving independence from Go.

**Date**: 2026-12-03

## 42. The non-Go reference provider uses the Python standard library only

**Decision**: `examples/providers/python/provider.py` depends on nothing outside the standard
library.

**Rationale**: its job is to prove the protocol is language-independent, not to demonstrate a
framework. A `pip install` step in CI introduces a third-party availability dependency into the
one test that is supposed to prove independence — it could go red for reasons unrelated to the
protocol.

**Date**: 2026-12-03

## 43. `HealthUnavailable` is a state of its own, not `HealthDisabled`

**Decision**: added `provider.HealthUnavailable` (`"unavailable"`) for a provider that is
registered but cannot be used. `HealthDisabled` keeps its single meaning: an operator switched
the provider off.

**Rationale**: this surfaced as a real defect during live verification, not as a design
preference. An external provider with a dead socket was registered with `enabled: true` and
reported `state: disabled`, because the health vocabulary had no term for "registered but
broken" and the nearest one was borrowed. An operator reading `enabled: true, state: disabled`
concludes that someone switched it off; the truth was that nothing had ever reached it and the
fault was in the configuration, which is theirs to fix but not their switch to flip. The two
facts also answer different questions — `enabled` is a decision, `state` is an observation —
and merging them makes the entry unreadable at exactly the moment someone is trying to diagnose
it.

**Rejected**: reusing `auth_failed` (wrong cause: nothing rejected anything, nothing answered);
reusing `unknown` (means "not observed yet", and this one has been observed — it failed); a
`reason` string with no dedicated state (callers branch on the state, so a reason-only signal is
invisible to anything that is not a human reading the list).

**Date**: 2026-12-03

## 44. One health vocabulary, defined once

**Decision**: `provider.AllHealthStates()` and `provider.HealthState.Valid()` are the only
definitions of the state vocabulary. The inline lists in `pkg/plugin/client.go`,
`pkg/plugin/conformance.go` and `cmd/catalog/plugin.go` were replaced with calls to them.

**Rationale**: the second real defect found while verifying was that the list was repeated in
three places. Adding `unavailable` meant editing all three, and missing one produces a provider
rejected by the catalogue for a state the catalogue itself invented — the worst kind of bug to
debug, because each component is individually correct and the disagreement lives in the gap
between them. `AllHealthStates()` also gives tests and documentation something to range over, so
"every state" is a fact rather than a list someone maintains by hand.

**Rejected**: a `switch` with a `default: return true` (accepts typos silently, which is the
failure mode being fixed); validating at only one boundary (the three boundaries exist because
they read different data — a client, a suite rule and a CLI report — and collapsing them would
mean changing what each one is allowed to see).

**Date**: 2026-12-03

## 45. What an unusable provider entry says about itself

**Decision**: the stand-in registered for a provider that could not be loaded reports the
configured `id`, no display name of its own (`Name` falls back to the `id`), an empty `Kind`, an
**empty capability set**, and the load failure as its health reason on every call. It is
registered with `source: "external"` like a working external provider.

**Rationale**: decision 39 settled that the entry must exist; this settles what it may claim. An
empty capability set is the honest answer and the safe one: the manifest never arrived, so
nothing is known about what the provider can do, and a guessed capability would let capability
selection route real work to a provider that is not there — the expensive direction to be wrong
in. `Kind` and the display name come from the same missing manifest, so inventing either puts a
wrong label on the entry someone is using to diagnose. Falling back to the operator's own `id`
is truthful without inventing. The reason is re-reported on every `Health()` call rather than
cached, so it names the same failure the log line named, and callers display it verbatim instead
of composing their own explanation.

**Rejected**: omitting the provider (decision 39's rejected option, restated here because this is
where it would be cheap to do by accident); guessing capabilities from the configured id or from
the provider's name; a generic "provider unavailable" reason with the cause only in the log
(forces an operator to correlate two places to learn one fact).

**Date**: 2026-12-03

## 46. Apache License 2.0

**Decision**: the project is licensed under Apache 2.0, with the canonical text vendored verbatim
into `LICENSE` rather than transcribed by hand.

**Rationale**: Apache 2.0 is permissive, includes an explicit patent grant, and is compatible with
the Go ecosystem this project depends on, so it imposes no friction on reuse while keeping the
patent and attribution terms that matter for a tool that links third-party libraries. The
alternative considered was MIT — simpler and shorter, but it is silent on patents, which is a real
gap for software that may attract contribution from organisations.

Two deliberate sub-decisions: `submodules/constitution` keeps its own licence (Apache here covers
this repository's code only), and per-file SPDX headers are not stamped across the tree — the
licence applies via `LICENSE`, and headers on sixty files would add noise without granting
anything further.

**Date**: 2026-12-03

## 47. No deployment specifics in the repository

**Decision**: host names, share paths, account names, library sizes and per-scan figures are not
committed. Documentation states results qualitatively ("a library of several hundred films", "a
large share of versions") and points the reader at the running service for their own numbers.

**Rationale**: those figures describe one private test library at one moment. In a repository they
read as if they were characteristics of the software, invite comparison, and leak the shape of an
operator's environment. They are development test data, and saying so is more honest than shipping
a table that a reader will mistake for an expectation. The engineering conclusions survive without
them — "duplicate version groups collapsed to zero" is the finding; the absolute counts were never
the finding.

Consequence for fixtures: tests still need non-ASCII paths, so they use neutral Cyrillic
placeholders. The coverage that motivated those fixtures is preserved; the resemblance to a real
share is not.

**Date**: 2026-12-03

## 48. The phase-1 suite rebuilds its binaries and tests the canonical API

**Decision**: `test_phase1.sh` rebuilds `catalog` and the API on every run, and builds the API from
`cmd/api-gin` — the canonical server — rather than `cmd/api`.

**Rationale**: the suite previously built only when the binary was absent, so it could pass or fail
against code that was not in the tree. It failed exactly that way during this work: an old
`./bin/api` reported `config.database.path is required`, a message no longer present anywhere in
the source, and the only way to see why was `strings bin/api`. A second inconsistency compounded
it: the suite built `./bin/api` from `cmd/api` (the legacy net/http server) while the README
documents `./bin/api` as the gin server — same filename, different program. Rebuilding every run
costs seconds and removes the entire class of doubt.

**Date**: 2026-12-03

## 49. Expensive LLM models are refused by default, not merely discouraged

**Decision**: an enabled provider whose model belongs to a heavy or reasoning family
(`deepseek-reasoner`, `gpt-4`, `gpt-5`, `o1`, `o3`, `opus`, `sonnet`, `*-pro`) is rejected at
startup. Opting in requires `allow_expensive_models: true` in the LLM config or
`CATALOG_ALLOW_EXPENSIVE_LLM=1`.

**Rationale**: a wrong model name is an expensive mistake that looks like a working system — the
pipeline keeps enriching films and the bill arrives later. A default has to survive somebody
copying a configuration from a blog post, so the cheap model is the default and the expensive one
must be asked for. The guard refuses rather than silently substituting a cheaper model, because
quietly running a different model than the operator configured would make every quality comparison
in the logs a lie.

Unknown model names are allowed: this guards against the well-known expensive tiers, not an
allowlist that would reject every new cheap model the day it ships. A *disabled* expensive provider
is also allowed, since keeping one configured but switched off is doing the right thing.

**Date**: 2026-12-04

## 50. Submodules point at real remotes so a fresh clone works

**Decision**: `submodules/constitution` uses its Codeberg upstream and `submodules/simkl-service`
uses a GitHub remote (private). Both previously used local filesystem paths.

**Rationale**: a local path makes a submodule unclonable everywhere except this machine, which
defeats the point of recording it. Verified by cloning the parent with
`--recurse-submodules` and confirming both pins resolved from those remotes.

Known fragility, recorded rather than hidden: the pinned constitution commit lives on an upstream
branch rather than on its main, so if that branch is deleted the pin breaks. Repointing it at a
commit on main would remove that risk.

**Date**: 2026-12-04

## 51. The README logo is verified by measurement, not by looking

**Decision**: `logo/logo.png` (source) is accompanied by `logo/logo-transparent.png` (trimmed,
alpha) and `logo/logo-readme.png` (160×220, alpha). `scripts/verify-logo.py` checks the asset, the
markup and the rendered result, and runs as a CI stage.

**Rationale**: assets rot quietly — a re-encode drops the alpha channel, a resize changes the
aspect ratio, a rename breaks the link — and none of that fails a test. The checks assert that the
corners are genuinely transparent, that the declared `width`/`height` equal the real pixel
dimensions (a mismatch is exactly what produces blur or stretching), that the file the README
names exists, that the logo sits below the badges, and that the drawn content stays inside its box
with live margins and is centred.

Transparency was produced by flood-filling from the four corners rather than mapping white
globally, so white *inside* the artwork — the clapperboard face — survives.

**Environmental limit, stated plainly**: no browser can render here. Snap-confined Chromium aborts
before painting (`Failed to create socket directory`) and headless Firefox fails as well, so the
render stage composes the layout deterministically with Pillow and says so in its output. The
composite asserts the same properties against pixel data; it is a real check, not a skipped one.

**Date**: 2026-12-04
