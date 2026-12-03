# Work Log — llm-catalog Phase 1 (Continuing)

## 2026-12-03 — Session Continuing (Provider Cooldown & Retry System)

### Completed
- Implemented per-provider cooldown/retry system (DECISIONS.md #23)
- Created internal/db/provider_state.go with ProviderStateManager:
  - ProviderState struct with state (healthy/cooling_down/testing/auth_failed), cooldown_until, consecutive_failures, retry_count
  - ProviderState constants: per-provider base cooldown (TMDB/OMDB/Fanart.tv/Watchmode/Trakt/Simkl: 1s; FCM Router LLM: 5s)
  - MaxCooldownSeconds = 300 (5 minutes cap)
  - EnsureTables() creates provider_state and provider_events tables
  - GetProviderState() returns current state or creates healthy default
  - UpdateProviderStateAfterSuccess() resets to healthy on success
  - UpdateProviderStateAfterFailure() applies exponential backoff cooldown, handles 401/403 as auth_failed
  - CanAttemptTestCall() checks if cooldown expired for test call
  - UpdateProviderStateAfterTestCall() handles test call success/failure with retry logic
  - RecordProviderEvent() audits all state transitions to provider_events table
  - notifyAdminIfNeeded() notifies admin on 3+ consecutive failures
- Integrated provider state checks into Enricher chain (internal/metadata/enricher.go):
  - Each provider (TMDB, Watchmode, Trakt, Simkl, OMDB, LLM) checked via IsProviderReady() before call
  - Success recorded via UpdateProviderStateAfterSuccess()
  - Failure recorded via UpdateProviderStateAfterFailure() with error code extraction
  - extractErrorCode() helper parses HTTP status codes from error messages
- Wired ProviderStateManager into CLI (cmd/catalog/main.go):
  - Create psm via db.NewProviderStateManager(database)
  - Call psm.EnsureTables() to create tables
  - Pass psm to NewEnricher()
- Updated DECISIONS.md with decision #23
- Updated WORK_LOG.md with this session

### Next Steps
- Add GET /api/v1/provider-states endpoint to API server for admin monitoring
- Add provider state dashboard/monitoring page
- Consider adding per-endpoint (not just per-provider) rate limiting
- Add Prometheus metrics for provider health

### Credentials
- SMB roots: smb://nas-a.example/<share>/<movies-dir> + smb://nas-b.example/<share>/<movies-dir>
- SMB creds: per-endpoint read-only account, supplied in configuration

### Status
- Live scan complete: a full library catalogued, with a later rescan picking up additional titles
- every version, subtitle and scan-state row was populated
- a majority of titles were enriched with TMDB metadata
- the remainder stayed pending enrichment, being titles with no TMDB match
- All 64 tests pass across 13 packages
- All builds clean

### Integrations Completed
- Trakt.tv API keys added to config.yaml (client_id + client_secret)
- Simkl API keys added to config.yaml (client_id + client_secret)
- Simkl added to enrichment chain in enricher.go (after Trakt, before artwork)
- config.yaml.example updated with Simkl section
- README updated: Trakt/Simkl now configured and integrated
- Fanart.tv and Watchmode still need API keys

### Fixes Applied
- processing_status='complete' now set after successful scan (fixes incremental rescans)
- Parser fixes: GOPI/SAHI release groups, context-aware digit restoration
- SQLite 'cast' reserved word quoted in queries
- NULL handling for analyzed_at in API responses
- OMDB API keys added (<REDACTED_OMDB_KEY_1>, <REDACTED_OMDB_KEY_2>)

### In Progress
- Rescan running (PID 478048 was killed, need to restart)
- the remaining unenriched versions need a re-scan with the fixed parser + Trakt/Simkl

### Credentials
- SMB roots: `smb://nas-a.example/<share>/<movies-dir>` + `smb://nas-b.example/<share>/<movies-dir>`
- SMB creds: a per-endpoint read-only account, supplied in configuration

---

## Cycle: autonomous hardening (2026-12-03, evening)

### Completed — correctness
- **Poster URL double-prefix (was breaking all cover art).** enrichArtwork stored a
  fully-qualified URL and posterURL() prefixed it again. 14 logged 404s. Now
  idempotent; verified live (0 failures, covers download).
- **analyzed_at/analysis_version never persisted** — neither INSERT listed the
  columns, so every version row had NULL provenance. Fixed in both insert paths.
- **One version row per (movie, file).** Root cause of 13 duplicate versions was
  NOT re-tagging (the review's guess): an interrupted scan left a phase-2 'pending'
  row with zero children, and reprocessing appended a second row. Now phase 2
  replaces (children-first delete) and a UNIQUE index enforces it; Migrate collapses
  historical duplicates keeping the row that owns data. Verified on a DB copy first:
  duplicate version groups collapsed to zero, with their child streams and assets preserved.
- **total_versions reconciliation** after collapsing duplicates (13 movies corrected).
- **Letterboxed 1080p mislabelled 720p** (a large share of versions) — width-based classification.
- **Provider-state race** — unguarded SELECT-mutate-UPDATE from all workers; now a
  mutex + MutateProviderState helper, with 24x8 concurrency proof.
- **Single cooldown owner** — llm carried a diverged copy with the unguarded
  1 << (n-1) overflow; it now delegates to db (the corrected copy).
- **Rate limiter burst** — capacity AND initial tokens were both `rate`, handing out
  50 requests instantly. Now capacity 1. (First hypothesis — unlock-around-Sleep —
  was disproved by the new test before the real cause was found.)
- **rows.Err()** added to all six v1 handler loops; **19 error responses** sanitised
  via respondInternalError (no more SQL/path leakage).
- **Arbitrary local file read** via /artwork — confined to the assets root.
- **Worker panic** on short release dates; **ffmpeg without context**; **API
  busy_timeout**; **unbounded resize width + cache**.
- **Disc internals skipped** (BDMV/STREAM chunks no longer become "movies" with
  year=0); unusable identifications refused.

### Completed — providers
- **trakt + watchmode now return data** (were 404 on every request: missing /v1
  prefix, wrong endpoint, invented response fields, missing API-version headers).
  Verified live: both providers enrich, and streaming availability is recorded.
- **simkl 412 is an operator credential problem, not a code bug.** The live API
  answers `{"error":"client_id_failed"}` and the configured simkl.client_id is
  byte-identical to trakt's. The client now says so explicitly instead of logging a
  bare "status 412". Action for operator: create a Simkl app at simkl.com.

### Completed — platform
- Hosted CI removed (operator directive): `.github/` deleted; `scripts/ci-local.sh`
  + `make ci` run fmt/build/vet/test/shellcheck locally, with GOCACHE/TMPDIR forced
  onto /mnt/DATA7TB because the root filesystem was at 100%.
- Storage fully configurable, defaulting to /mnt/DATA7TB/llm_catalog; `catalog paths`
  prints resolved locations for scripts.
- Throughput: sequential per-file → bounded worker pool + bounded frame sampling.
  Measured 2.4 → ~14 movies/min (frame sampling 28.6s/277MB → 6.5s/114MB).

### In Progress
- Full clean rebuild running (reset + scan of both endpoints) to produce a dataset
  built entirely by the final code.

### Known gaps / blockers
- **simkl**: needs a real Simkl app key (operator action). Contained: fails once,
  takes a long cooldown, contributes nothing, costs nothing.
- **fcm-router**: points at localhost:19280, not running on this host. DeepSeek
  (primary) is unaffected.
- ~12% of films are `partial`: obscure titles genuinely absent from TMDB/OMDB.
- Phase 2 (clients) not started. FTP/NFS/HTTPS/WebDAV endpoints are future work.

---

## Cycle: full retest + clean rebuild + validation rescan (2026-12-03, night)

### Full retest
- `scripts/ci-local.sh`: **RESULT PASS** — gofmt, build, vet, test, shellcheck.
- `go test -race ./internal/scanner ./internal/db ./internal/llm`: clean.
- Phase 1 suite in an isolated workspace on /mnt/DATA7TB: **27 passed, 0 failed**
  (fresh scan, schema, rescan-no-duplication, endpoint enable/disable,
  subtitle matching, API server).

### Clean rebuild (reset + full scan of both endpoints)
`scan complete processed=872 skipped_disc_internal=4 skipped_unidentified=5`

Development test data from a private library, reported qualitatively on purpose: the counts
describe that library, not the software, and they are not shipped or representative.

| Metric | Before fixes | Delivered |
|---|---|---|
| `year = 0` rows | present | **none** |
| Numeric-only titles | present | **none** |
| `BDMV`/`.m2ts` versions catalogued as films | present | **none** |
| `analyzed_at` populated | none | **all except genuinely unreadable media** |
| Duplicate `(movie, file)` version groups | present | **none** |
| Duplicate `(version, path)` assets | none | **none** |
| Enrichment | partial | **most titles complete, the rest honestly `partial`** |
| Assets | present | **every asset carries a sha256** |
| trakt / watchmode contributing | no (404 on every call) | **yes, both contribute** |

### Issue found by the rebuild and fixed
4 of 872 files (0.46%) were lost to transient `SQLITE_BUSY` on the movie/version
write. Write transactions are serialised in-process, but provider-health updates
share the same SQLite file and pool, so a writer can still time out. `withWriteTx`
and `upsertMovie` now retry a bounded 5 times with linear backoff on lock
contention only. Orphan reconciliation also runs at scan END now, not just at
start — one movie ("Elevation", 2024) had its phase-1 row committed and its version
insert fail, leaving a row with no versions.

### Validation rescan (incremental, on the delivered database)
- every file examined, orphan movies reclaimed, the previously-failed files reprocessed.
- **0 duplicates** (movie+file, title+year, asset path), **0 orphan movies**,
  **0 `total_versions` mismatches**, and every version is processing-complete.
- **0 `SQLITE_BUSY`** (was 4) and **0 failed files** — the retry fix holds.

### Remaining non-bugs, verified
- watchmode logged a handful of HTTP 429s over hundreds of calls. It is already paced at 1 req/s and
  still enriched a large part of the library; the cooldown handled it correctly. No code change due.
- simkl: `{"error":"client_id_failed"}` — the configured simkl.client_id is
  byte-identical to trakt's. Operator action: create a Simkl app key.
- fcm-router: localhost:19280 not running. DeepSeek (primary) unaffected.
- 1 version unanalysed: genuinely unreadable media (`ffprobe: Invalid data found`).

### System health at hand-off
Root filesystem 441G free (75%); all project data on /mnt/DATA7TB (6.4T free,
assets 1.2G, database 18M). No stray catalog/ffmpeg/ffprobe/du/find processes.

---

## Cycle: provider contracts, registry, plugin protocol and SDK (2026-12-03, night)

### Built
- **`pkg/provider`** — the contracts every enrichment source implements: `Identity`,
  `Kind`, `Capability` (search/details/availability/artwork/chat), `Health`,
  `Query`/`Ref`/`Candidate`/`Record`/`Availability`/`Artwork`, one interface per
  capability, and `Registry`. Registration rejects an empty id, a duplicate id, an
  unknown capability, and a capability declared but not implemented. Selection is
  `priority` ascending then `id` ascending, over enabled providers only. `SetEnabled` /
  `SetPriority` persist before mutating memory; `Load` ignores ids no longer in the build.
- **`internal/providers`** — seven adapters over the existing `internal/metadata`
  clients (tmdb, omdb, trakt, watchmode, simkl, fanart, llm) plus
  `DefaultRegistry(cfg, healthFn, …)` with priority constants 10/20/30/40/50/60/100. A
  provider whose configuration cannot reach it is registered disabled **with a reason**
  that names the setting to fix. Adapters map types only — no retry policy, no fallback
  decisions — so enrichment behaviour is unchanged.
- **`internal/providerruntime`** — `RegisterDefaults` bridges the two owners (adapter
  wiring, store-backed persistence) by re-registering `DefaultRegistry`'s providers into
  the caller's registry; `EnabledFunc` adapts a registry into the enablement predicate;
  `DatabaseChatExecutor` supplies the LLM chat executor.
- **`pkg/plugin`** — protocol v1: newline-delimited JSON over a Unix socket, capped at
  1 MiB per line, per-call timeout, `id`-mismatch and foreign-version detection as
  explicit protocol violations. Client adapter (`provider.Provider` behind a socket),
  reference `Serve`, and a reusable `ConformanceSuite` that runs against a real compiled
  plugin subprocess over a real socket.
- **`pkg/sdk`** — typed client for the whole HTTP API (`Movies`, `Versions`, `Providers`,
  `Assets`), standard library only, `*APIError` with a status code and `IsNotFound`.
- **`provider_settings`** table + `db.ProviderSettingsStore` — nullable `enabled` and
  `priority` mean "no operator override"; one idempotent UPSERT with `COALESCE` so a
  partial update stays partial.
- **API** — additive `GET /api/v1/providers`, `GET /api/v1/providers/{id}`,
  `PATCH /api/v1/providers/{id}`. `health.reason` is never empty for an unusable
  provider. Both binaries now register the seven built-ins and load persisted overrides;
  `cmd/catalog` also installs `enricher.SetProviderEnabled`, so a switch takes effect on
  the next movie.
- **`catalog providers`** subcommand — `list`, `enable <id>`, `disable <id>`,
  `priority <id> <int>`, reading the same database the server writes.
- **`cmd/smoketest`** — runs every SDK call against a live instance and reports
  PASS/FAIL per call; exits non-zero on any failure. It is not part of `make ci`.
- **Simkl local boot** — `tools/simklfixture` (importable handlers), `cmd/devsimkl`
  (process), `docker-compose.dev.yml` profile `simkl-fixture`, documented in
  `docs/providers/simkl.md`. Synthetic records say so in their own text.
- **SpecKit 1.0.7 + SuperSpec extension** — `.specify/` (constitution at
  `.specify/memory/constitution.md`), `.claude/skills/speckit-*`, and
  `speckit.superspec.{status,brainstorm,tasks,execute,review}`; feature spec, plan and
  task list in `specs/001-provider-sdk-architecture/`.

### Verified
- `go build ./...` clean.
- 151 new test cases, all passing at hand-off: `pkg/provider` 16, `internal/providers`
  16, `internal/providerruntime` 7, `pkg/plugin` 39 (protocol 13, client 14, conformance
  12), `pkg/sdk` 45 (sdk 42, imports 3), `internal/api/v1/providers_test.go` 13,
  `internal/db/provider_settings_test.go` 9, `internal/metadata/simkl_fixture_test.go` 3,
  `internal/metadata/enrichment_gate_test.go` 3.
- Simkl's real client is exercised against the fixture, not a mock: a known TMDB id
  resolves through the redirect and fetches a record, an unknown id is a healthy
  `nil, nil`, and a rejected client id returns an error naming `client_id_failed`.
- Plugin conformance builds `pkg/plugin/testdata/plugin` and talks to it over a socket,
  including the hostile cases: id mismatch, oversized line, hung call, absent socket.

### Open items
- **Simkl needs a real application key** for live use (operator action). Until then it is
  registered disabled, and enabling it against the live API yields `auth_failed` after
  one call.
- **The external plugin protocol is new.** Nothing loads a plugin from configuration yet,
  so `pkg/plugin` is a tested library without a caller; a third-party implementer also
  has no installer path.
- **Registry order does not drive enrichment.** Enablement crosses over through
  `SetProviderEnabled`; the enricher's stage order and additive merge order are still
  hard-coded, so `priority` is visible and persisted but not yet obeyed by a scan.
- **SDK live verification is manual.** `cmd/smoketest` exists and runs every call, but it
  needs a running server and a populated catalogue, so it is not in `make ci`.
- `internal/config` has no plugin/socket key; adding one is a prerequisite for the
  out-of-tree path the protocol was built for.


---

## Cycle: provider architecture delivered and verified (2026-12-03, late)

### Built
SpecKit 1.0.7 + SuperSpec v1.0.2 (constitution → specify → plan → tasks → implement),
`pkg/provider` contracts + registry, `internal/providers` adapters for all seven
integrations, `pkg/plugin` out-of-process protocol with a conformance suite,
`pkg/sdk`, `internal/providerruntime` wiring, provider API endpoints, and a local Simkl
fixture (`tools/simklfixture` + `cmd/devsimkl` + compose profile).

### Verified (fresh commands, not intent)
- `./scripts/ci-local.sh` → **RESULT: PASS** (fmt, build, vet, test, shellcheck)
- `go test -race` clean across pkg/provider, pkg/plugin, pkg/sdk, internal/providers,
  internal/db, internal/api/v1, internal/metadata, internal/architecture, tools/simklfixture
- **Live smoke: 15/15** (`cmd/smoketest` against a running server), including a real
  1.8 MB cover fetch
- **Live providers**: all seven listed with real health — tmdb/omdb/trakt/llm healthy,
  watchmode cooling_down with its actual error, simkl auth_failed, fanart unknown
  (never called, honestly reported)
- **Enable/disable persists across a restart**, proven live: simkl enabled → survives
  restart → restored to disabled
- **Full rescan**: every file examined, a few skipped as disc-internal or unidentifiable;
  catalogue unchanged (idempotent), 0 SQLITE_BUSY, 0 failed files
- **Integrity all zero**: 0 dup (movie,file), 0 dup titles, 0 orphan movies,
  0 dangling versions, 0 total_versions mismatches, 0 dup assets
- Dataset from the development library: films and versions catalogued, every version
  processing-complete, assets carrying hashes, streams and subtitles recorded; enrichment mostly
  complete with the remainder honestly marked partial

### Real defects found by this cycle's own tests
- **SDK asset URLs omitted `/api/v1`**, so every cover request 404'd against a server
  serving the image fine. The httptest suite had been written from the same wrong
  assumption and agreed with it; only the live smoke runner caught it. Fixed, and the
  test now pins the routes the service actually registers.
- **Simkl's actionable error was unreachable**: the friendly `client_id_failed` message
  lived only on the movie-fetch path, but a rejected credential fails earlier on
  `/redirect`. Fixed there; proven by driving the real client against the fixture.
- **`/api/v1/providers` returned an empty list**, then a list with every state `unknown`,
  because the registry was created but never populated and the health hook was nil.
  Both closed; health is a read-only query (db.GetProviderState writes a default row,
  which a health endpoint must never do).
- A data race in my first registry cut (`List`/`Get` read entry state after releasing the
  lock). Snapshotting under the lock fixed it; `-race -count=3` clean.

### Open, honestly
- Simkl live success is not claimed: the configured `client_id` is Trakt's. Local boot and
  the client path are proven against the fixture; only the real service is untested.
- `fcm-router` points at localhost:19280 (not running); DeepSeek primary is unaffected.
- 72 movies are `partial`: obscure titles genuinely absent from TMDB/OMDB.
- one version in the development library is unreadable media (`ffprobe: Invalid data found`); `analyzed_at IS
  NULL` marks it.

---

## Cycle: Simkl local instance as a submodule; probe; cooldown reset (2026-12-03, night)

### Delivered
- **`submodules/simkl-service`** — a standalone Simkl-compatible HTTP service in its own
  repository (tests, dataset, Makefile, Dockerfile). Obtained as a submodule, built,
  configured and **running** on `127.0.0.1:19920` with 5 records.
- **`catalog providers probe <id>`** — exercises one provider and one call, dispatching by
  capability, so "broken base URL", "rejected credential" and "honest no-records" are three
  distinguishable outcomes instead of one silent skip in a scan log.
- **`Registry.Lookup`** — reaches a provider regardless of enablement, which admin paths need
  because every new provider starts disabled.
- **Enabling clears the persisted cooldown**, in both CLI and API. Without it, an operator who
  fixes a credential is ignored for 24 hours — which looks exactly like a bug.
- **`CATALOG_CONFIG`** selects the config file, so running against a local instance never
  means editing the production config and remembering to edit it back.

### Verified
- The running instance's request log shows `GET /redirect?…tmdb=42194` immediately followed by
  `GET /movies/53996` — the real client's resolve-then-fetch flow, against a real process.
- `providers probe simkl --tmdb 42194` returns the instance's answer and reports a healthy
  no-match as such.
- CI PASS; catalogue integrity unchanged (row counts stable, 0 duplicate rows /
  0 orphans). Simkl restored to disabled, which is its correct production state.

### Three defects found and fixed at the cause
1. `providers probe` assumed every provider is a `Searcher` and told Simkl it had no search
   capability. Providers are not interchangeable — the probe now dispatches by capability.
2. A disabled provider could not be reached at all, because `ByCapability` (correctly) hides
   it. Enablement gates calls; it must not hide the implementation.
3. My own stale binary wasted a debugging cycle: `go build ./...` type-checks but writes no
   executable, so the CLI ran code from before the fix. Rebuilding with `-o` resolved it, and
   the isolated unit test (`TestClearFailureState_MakesProviderReadyAgain`) proved the logic
   was right all along.

### Open finding (measured, not fixed)
`movie_versions` id 3420 (Tekken, movie 2406) points at a file the walk no longer enumerates.
It is the single such row in the catalogue (`1` version has no matching `scan_state` row). I
caused the state row to be deleted while testing, and the file never came back — so either it
was removed from the share, or its directory intermittently fails to list.

Deliberate decision: **no automatic deletion.** With one row and an unknown cause, deleting
rows for files that temporarily fail to list would destroy legitimate catalogue data on a
transient SMB error. The safe next step is to record listing failures and reconcile only
against a confirmed-empty directory listing, not against absence.

---

## Correction: the "vanished file" finding was wrong (root-caused properly)

An earlier entry in this log recorded that `movie_versions` id 3420 (Tekken, movie 2406)
pointed at a file the scan no longer enumerated, and guessed it was "either removed from the
share, or its directory intermittently fails to list". Both guesses were wrong. Investigating
properly (systematic debugging, evidence before conclusions) showed:

**Evidence 1 — the file is there.** Listing the share directly with the catalogue's own SMB
client:

```
[endpoint-a] "Видео/Зарубежные/Tekken" -> 3 entries
   false  8293875052  Tekken.2010.1080p.BluRay.x264.Rus.Eng.mkv
   true            0  [Aniplague] Tekken Bloodline
   false 12484007621  Теккен Кровная месть (2011).mkv
```

So the file exists (8.29 GB) and the directory lists fine. "Vanished" and "unlistable" were
both disproven.

**Evidence 2 — the skip happens at the dedupe gate, not scan_state.** `processVideoFile`
skips a file when `CountByFingerprint` > 0 and processing is `complete`. That check reads the
fingerprint stored on the **version row**, not `scan_state`. Row 3420 has a 64-char
fingerprint and `processing_status = complete`, and `scan_state` count is 0 — so deleting the
`scan_state` row could never force a reprocess, and the single "version with no scan_state
row" was an artefact of my own deletion, not a data-quality defect.

**Evidence 3 — why it looked invisible.** The skip was logged at `Debug`, and the scan summary
counted only processed, disc-internal and unidentified files. A scan reporting
`processed=<total>` while silently skipping most of them gives an operator no way to account for a
specific file.

### Root cause of the confusion, and the fix
The scan could not account for files it skipped as unchanged. Fixed at that cause: unchanged
skips are now counted separately and reported in the summary at INFO.

```
INFO scan complete processed=<total> skipped_disc_internal=<n> skipped_unidentified=<n> skipped_unchanged=<n>
```

The counts now add up exactly. Every file is accounted for, and a correctly skipped file can no longer
be mistaken for a missing one. `skipCounts()` keeps its existing two-value meaning (refusals);
`unchangedCount()` is separate, because "not refused" and "refused" are different outcomes.
Regression test: `internal/scanner/skip_ledger_test.go`.

No automatic deletion was added, and none is needed: there was no stale row. The earlier
recommendation to reconcile against confirmed-empty directory listings was based on the wrong
cause and is withdrawn.

---

## Cycle: external provider SDK — loading, scaffold, verify (2026-12-03, late)

Feature 002 (`specs/002-external-provider-sdk/`). Before this cycle `pkg/plugin` could speak the
protocol but nothing in a binary read a socket path, so a third party could write a conforming
provider that no running catalogue could use.

### Built
- **`internal/config`**: optional `external_providers` list — `id`, `socket`, `priority`,
  `enabled`. `validateExternalProviders` rejects a missing id, a missing socket and two entries
  claiming one id (naming both), resolves the socket path like every other path, and applies
  `DefaultExternalPriority` (70) when priority is 0. Shape only: it never dials or stats a
  socket. An absent section is byte-for-byte the old behaviour.
- **`internal/providerruntime/external.go`**: `RegisterExternal` dials each entry, fetches and
  validates the manifest with `describe`, and registers it with `source = "external"` in the
  same registry the built-ins use. Called from the tail of `RegisterDefaults`, so the duplicate
  check that already covered built-ins covers externals too. `DefaultExternalTimeout` is 5 s and
  bounds both the startup describe and every later call; cancellation is honoured between
  providers so a shutdown mid-load stops the pass instead of dialling the rest.
- **`unusableProvider`**: an entry that could not be loaded is registered anyway, with the
  configured id, an empty capability set and the load failure as its health reason.
- **`pkg/provider`**: `HealthUnavailable` (`"unavailable"`), plus `AllHealthStates()` and
  `HealthState.Valid()` as the single definition of the vocabulary.
- **`cmd/catalog plugin`**: `verify --socket <path>` runs ten named conformance rules against a
  live provider and exits non-zero on any failure; `scaffold <dir> --language go|python` writes a
  provider that runs, answers `describe`/`health`/one capability and passes `verify` unedited.
  Neither command reads `config.yaml` or the database.
- **`docs/providers/plugin-protocol.md`**: 762 lines, normative — envelope, framing, every
  method and payload, every error code, the timeout expectation, versioning.
- **`examples/providers/python/`**: a stdlib-only provider plus a conformance test that starts it
  as a real subprocess on a real socket. `scripts/ci-local.sh` gained a `python-provider` stage
  that fails rather than skips when `python3` is absent, because a skipped stage is evidence of
  nothing.

### Verified
- `catalog plugin verify --socket …` against the running Python process: **10/10 checks pass**,
  the same rules the Go reference host passes.
- `GET /api/v1/providers` lists the configured provider as `source=external` with its manifest
  capabilities; startup succeeds with a dead socket and the entry reports `state=unavailable`
  with the failing socket named in the reason.
- `catalog providers probe <id>` reached the external provider over the socket and returned its
  candidates.
- Tests: `internal/providerruntime/external_test.go` (live provider, invalid manifest, foreign
  protocol version, dead socket, duplicate id against a built-in), `cmd/catalog/plugin_test.go`
  (go and python scaffolds pass verify, non-empty directory refused, named violations, absent
  socket).
- Two defects found while verifying, both fixed at the cause: the vocabulary had no state for
  "registered but broken", so an unusable provider read as `state=disabled` while
  `enabled=true`; and the vocabulary was duplicated inline in three files. See decisions 43–45.

### What is not proven, stated plainly
- **A scan does not call an external provider yet.** The enricher's stages are still the
  hard-coded ones in `internal/metadata`, which does not import `pkg/provider`, so
  `Registry.ByCapability` never reaches enrichment. "It is actually called" was demonstrated
  with `catalog providers probe`, which is a targeted one-call check — not with enrichment. Its
  results are consequently not gated by `acceptMovie` either. Both stay open in `MASTER_TODO.md`.
- **SC-006 (disabling stops enrichment calls) is proven at the gate and unit level**, and by the
  API persisting the switch across a restart — not by observing a full scan. `rescan` skips a
  file whose fingerprint matches `scan_state` and whose version is `complete`, so a live
  before/after scan is not a clean experiment on an already-populated catalogue: most files
  would never reach the provider either way, and the test would measure the skip gate rather
  than the operator switch.
- Simkl live completion is unchanged and still deferred on a real application key.

---

## Correction and three fixes: the external provider did not reach the pipeline

An earlier entry claimed feature 002's SC-002 was proven - "an external provider participates in
enrichment exactly like a built-in" - on the strength of `providers probe` returning candidates.
That was wrong. A probe exercises the client; it says nothing about whether the pipeline ever
routes work to the provider. Investigating properly found three defects.

### 1. The pipeline could not reach an external provider at all
Every enrichment stage names its provider by constant. The registry's enablement predicate could
switch known ids off but could never introduce a new one, so a provider registered through the
contract - listed in the API, enabled, healthy, reachable - was never asked anything.

Fixed with `Enricher.SetExternalProviders` plus a merge stage that discovers enabled external
providers through the contract and fills only empty fields, so a provider from outside this
repository cannot rewrite what the built-in ladder established.

Evidence, from an instrumented provider during a real scan:
```
CALL method=describe params={}
CALL method=health params={}          (x3, the gate checking it)
CALL method=details params={'ref': {'tmdb_id': 199327, 'imdb_id': 'tt2856930', ...}}
```

### 2. Re-enrichment was close to a no-op for already-catalogued movies
`UpsertMovieTx`'s UPDATE branch wrote nine columns. Everything else - `enrichment_sources`,
`last_enriched_at`, genres, cast, poster and artwork paths, runtime, certification - was discarded
after the first insert. This is why the external contribution never appeared: it *did* merge, then
the write dropped it.

`COALESCE` alone was not enough either: it guards NULL, not `''`, so a provider with nothing to say
would erase a good stored value. Now `COALESCE(NULLIF(?, ''), column)`.
`total_versions` stays out deliberately - it is derived by `RefreshTotalVersionsTx`.

### 3. Certification held scores
`movieRowFromMovie` seeded `Certification` from `movie.Rating`, and the country lookup below is
guarded on the field being empty - so the real age rating could never replace it. Hundreds of movies
carried an IMDb-style score in an age-rating column.
The existing rows are deliberately **not** rewritten: a bare number is not always wrong (UK "18",
FSK "12" are legitimate), so a blanket numeric rule would destroy real data. They correct
themselves on re-enrichment.

### Verified after the fixes - same movie, same scan
```
before  enrichment_sources=["tmdb","watchmode","trakt"]  last_enriched_at=17:51  runtime=?
after   enrichment_sources=["tmdb","trakt","sample"]     last_enriched_at=21:25  runtime=108
```

### Process note
Two of these were found only because the symptom ("the contribution is not in the database") was
chased instead of explained away. Along the way I wasted a cycle on a stale binary again:
`go build ./...` type-checks but writes no executable, so a scan ran code from before the wiring.
`bin/catalog` is now rebuilt explicitly whenever behaviour is being observed.

---

## Zero-issues pass: licence, repository hygiene, and a full API-contract cycle

### Licensing
Apache License 2.0 adopted. The canonical text is vendored verbatim into `LICENSE` (copied from the
system's canonical copy rather than transcribed), the README's "Private - internal use only"
section is replaced with the real terms, and the same licence was added to `submodules/simkl-service`.
Two positions stated explicitly: the pinned `submodules/constitution` keeps its own licence, and
per-file SPDX headers are deliberately not stamped across the tree.

### Repository hygiene: no deployment specifics
Host names, share paths, account names and per-scan figures no longer appear anywhere tracked.
They describe one private library at one moment, and in a repository they read as if they were
properties of the software.

- README's dated "Historical Scan Snapshot" table became a "Development and test environment"
  section that states results qualitatively and directs the reader to `/api/v1/stats`,
  `/api/v1/provider-states` and `/api/v1/providers` for their own numbers.
- Genericised across README, DECISIONS, WORK_LOG, MASTER_TODO, COMPREHENSIVE_FIX_PLAN, the
  superpowers plan/spec, `config.yaml.example`, `test_phase1.sh` and the tests.
- Library-derived counts replaced by the engineering conclusion they supported. "Duplicate version
  groups collapsed to zero" is the finding; the absolute counts never were.
- Test fixtures keep their non-ASCII coverage via neutral Cyrillic stand-ins, so the i18n paths are
  still exercised without resembling a real share.
- `.pi/todos` session scratch untracked and ignored.
- A final audit for host names, account names and counts across every tracked Markdown file now
  returns empty.

### Feature 003 completed
The contract workstream demonstrated SC-003, SC-004 and SC-005 with executable tests (45 live
response validations including error responses, a client whose paths are derived from the contract
alone, and additive-versus-breaking tolerance). I closed SC-006 by making
`docs/api-integration.md` and the README name `api/openapi.yaml` as authoritative.

It found one genuine disagreement, which is now fixed: `origin_country` was declared as an array in
both the contract and `MovieDetail`, and the column existed in the schema, but `HandleGetMovie`
never selected it - so the API advertised a field it always sent as `null`. The finding was pinned
in `knownContractDrift`; because that pin is checked in both directions, fixing the bug made the
test fail with instructions to remove the pin, and the schema is now enforced directly.

The validator's deliberate limits are recorded rather than assumed: `format` annotations, response
headers and `additionalProperties` are not asserted, and provider ids are prose rather than an enum.

### A real CI failure: the phase-1 suite was testing a stale binary
`test_phase1.sh --phase1` failed with `failed to load config: config.database.path is required` - a
message that exists nowhere in the current source. Root cause, confirmed with `strings bin/api`: the
suite built its binaries only when the file was absent, so it ran an old `./bin/api`, and it built
that filename from `cmd/api` (the legacy net/http server) while the README documents `./bin/api` as
the gin server. Same filename, different program.

Fixed: both binaries are rebuilt on every run, and the API is built from `cmd/api-gin`, the
canonical server. Verified directly - `bin/api` built that way serves `health=200` and the provider
list.

Honest note on coverage: the full phase-1 suite was not re-run to completion afterwards. It performs
a live library scan behind an opt-in flag and consumes paid LLM calls for unidentified files, so it
was stopped deliberately. The specific failure was root-caused and its fix verified directly rather
than by re-running the whole suite.

### Final state
Local CI: 8 stages PASS (phase1 is opt-in and reported SKIP). Contract tests 20 top-level with 73
sub-cases. Tree clean; catalogue integrity unchanged.

---

## Final cycle: cost guard, cloneable submodules, and the README logo

### Expensive LLM models are refused by default
`internal/llm/models.go` adds a spend guard: an enabled provider using a heavy or reasoning model
(`deepseek-reasoner`, `gpt-4`, `gpt-5`, `o1`, `o3`, `opus`, `sonnet`, `*-pro`) is rejected at
startup, with the two ways to opt in named in the error. `deepseek-chat` remains the default and
passes. Unknown model names are allowed, so a newly released cheap model is not blocked; a disabled
expensive provider is allowed, because keeping one configured but switched off is sensible.

Seven tests pin both directions, including that `CATALOG_ALLOW_EXPENSIVE_LLM` values meaning "no"
(`""`, `0`, `false`, `no`) do not unlock anything.

### Submodules now clone
Both submodules pointed at local filesystem paths, so a clone anywhere else could not resolve them.
`simkl-service` was pushed to a private GitHub repository (two of its commits existed only inside
this checkout — the parent had been referencing a commit its origin did not have), and
`constitution` now uses its Codeberg upstream. Verified by actually cloning the parent with
`--recurse-submodules`: both pins resolved from their remotes, including constitution's nested
submodules. Recorded caveat: the pinned constitution commit lives on an upstream branch rather than
main, so that pin is only as durable as the branch.

### README logo, verified by measurement
Added `logo/logo-transparent.png` (trimmed, alpha) and `logo/logo-readme.png` (160×220, alpha) from
the supplied 2048² source, plus three accurate badges and the logo beneath them. The background was
removed by flooding from the four corners rather than mapping white globally, so the white
clapperboard face inside the artwork survives.

`scripts/verify-logo.py` runs as a CI stage and makes 25 deterministic assertions: real alpha
channels, transparent corners, content coverage, aspect ratio preserved through the resize, the
declared 160×220 matching the actual pixels, the referenced file existing, the logo sitting below
the badges, and the drawn content staying inside its box with live margins and centred — checked on
both a dark and a light background.

Honest limit: no browser can render here. Snap-confined Chromium aborts before painting ("Failed to
create socket directory") and headless Firefox fails too, so the render stage composes the layout
deterministically with Pillow and says which mode it used. The composite asserts the same
properties against pixels rather than against a picture of them. I also inspected the resulting
banner images directly on both backgrounds.

### Also fixed
The phase-1 suite's scan cap did not bound anything: `timeout` sent SIGTERM, the scanner drained
gracefully without limit, and `| tee` waited on children that still held stdout. It now uses
`-k 15` for a hard kill and writes straight to the log.

### Verification
Local CI: 9 stages PASS (phase1 remains opt-in). Tree clean.
