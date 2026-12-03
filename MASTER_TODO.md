# MASTER TODO — llm_catalog Phase 1 delivery

Autonomous orchestration log. Single source of truth for the backlog.

Legend: `[ ]` open · `[x]` done · `[~]` in flight · `[!]` resolved-after-blocker

W7–W10 are ticked on the recorded results of the 2026-12-03 cycles logged in
[WORK_LOG.md](WORK_LOG.md): the clean rebuild finished (`scan complete processed=872
skipped_disc_internal=4 skipped_unidentified=5`), the local CI gate reported PASS with
the Phase 1 suite at 27 passed / 0 failed, and the live REST API smoke test is recorded
as PASSED below.

## Status

| ID | Workstream | Owner | Status |
|---|---|---|---|
| W1 | Assets FK + missing `created_at` bug | main | [x] |
| W2 | API handler tests (53 cases) | agent:api-tests | [x] |
| W3 | Metadata provider tests (72 cases) | agent:metadata-tests | [x] |
| W4 | LLM package tests (44 cases) | agent:llm-tests | [x] |
| W5 | Assets package tests (45 cases) | agent:assets-tests | [x] |
| W6 | Documentation sync | agent:docs-sync | [x] |
| W7 | Full live scan, both SMB endpoints | main | [x] |
| W8 | DB content audit | main | [x] |
| W9 | Live REST API smoke test | main | [x] |
| W10 | `test_phase1.sh` end-to-end run | main | [x] |
| W11 | Remove empty leftover dirs | main | [x] |
| W12 | Provider contracts + registry (`pkg/provider`) | main | [x] |
| W13 | Built-in adapters + `DefaultRegistry` (`internal/providers`) | main | [x] |
| W14 | Provider API endpoints + `provider_settings` persistence | main | [x] |
| W15 | Out-of-process plugin protocol (`pkg/plugin`) | main | [x] |
| W16 | Typed Go SDK (`pkg/sdk`) + `cmd/smoketest` | main | [x] |
| W17 | Install an external plugin from configuration | main | [x] |
| W18 | Drive enrichment **order** from the registry | — | [ ] |
| W19 | Run `cmd/smoketest` against a live instance as part of the gate | — | [ ] |
| W20 | Reconcile `specs/001-…/tasks.md` with what landed (44 boxes unchecked) | — | [ ] |
| W21 | Call a registered external provider from the scan's enrichment path | — | [ ] |
| W22 | Reconcile `specs/002-external-provider-sdk/tasks.md` with what landed | — | [ ] |
| W23 | Print `plugin` and `providers` in `catalog`'s own usage text | — | [ ] |

## Bugs found and fixed this cycle

1. **`assets` rows were never written (two independent causes).**
   - `InsertAssetTx` was passed a *movie* ID into `assets.version_id`, which is
     `NOT NULL REFERENCES movie_versions(id)`; FK enforcement rejected it and the
     error was swallowed by `slog.Warn`.
   - `InsertAssetTx`/`InsertAsset` never set `created_at`, also `NOT NULL`, so the
     insert failed unconditionally even with the right ID.
   - Fix: new `insertAssetsTx` runs after `InsertVersionTx` and uses `versionID`;
     both DB functions now write `created_at` and `sha256`; the scanner measures
     real dimensions, byte size and hash via `describeAsset`.
   - Regression test: `TestInsertAssetsTx_UsesVersionID`.

2. **`Reset` always failed** on a database that had never run the provider path:
   it deleted from `provider_state`/`provider_events`, which only exist after
   `EnsureTables`. Fix: schema-aware delete that skips missing tables.

3. **`SQLITE_BUSY` storms.** `PRAGMA busy_timeout` was applied with a one-off
   `Exec`, so only one pooled connection had it. Fix: driver DSN pragmas
   (`journal_mode`, `foreign_keys`, `busy_timeout`, `synchronous`) applied to every
   connection, plus a startup assertion that the timeout is really in effect.

4. **Whole films were downloaded into RAM for thumbnails.**
   `downloadToTemp` read the entire file via `smb.ReadFile` before running ffmpeg,
   and files over 500 MB were silently skipped. Fix: exported
   `analyzer.ServeMedia`, which exposes the SMB file over a loopback HTTP server
   with Range support; ffmpeg now reads `http://127.0.0.1:PORT/media` directly.
   No download, no memory spike, no size cap. Verified live: ffmpeg argv shows the
   HTTP URL and no `catalog-*.mp4` temp file is created.

5. **API returned 500 / failed to scan on NULL columns.** Every metadata column is
   nullable, and `database/sql` cannot `Scan` NULL into a Go value, so list,
   detail and search endpoints broke for most real rows. Fix: `COALESCE` on every
   nullable column.

6. **`POST /api/v1/movies/:id/reprocess` returned 200 for unknown IDs.** Fix: 404.

7. **Corrupt covers were reused forever.** The "already downloaded" check only
   looked at `size > 1024`, bypassing the real validator. Fix: reuse only when
   `validateCover` passes, otherwise re-download.

8. **Orphaned-asset cleanup parsed filenames incorrectly** (chained `Sscanf`
   errors, wrong `err` tested). Fix: `movieIDFromAssetName`.

9. **Watchmode key rotation matched error text** (`strings.Contains(err, "401")`)
   instead of the status code, so a real 401 whose message differed never rotated.
   Fix: typed `providerStatusError` + `isRetryableKeyError`.

10. **LLM chain bugs**: `%w` wrapping a nil error produced a garbage message when
    every provider was skipped; provider failures were recorded twice (in
    `postJSON` and again in `IdentifyMovie`), double-counting every 429/401/403;
    the retry loop slept after the final attempt.

11. **`smb.ReadFile`/`HashFile` never normalised the leading `/`.** go-smb2 rejects
    a leading separator once it converts paths to backslashes, so content hashing
    and subtitle reads failed on every real catalogue path. Fix:
    `smb.NormalizePath`, applied consistently.

12. **Stub removal.** `internal/analyzer` shipped three `"not implemented"`
    functions and `AnalyzeVideo` was never called, so `movie_versions` video
    columns and the `video_streams` table were never populated. `metadata` had a
    fake `OMDB.Details`. All replaced with real implementations or deleted.

13. **15 `DEBUG` `Fprintf(os.Stderr, …)` calls** were left in the scanner hot path;
    removed in favour of structured logging.

## Verification

- `go build ./...` clean, `go vet ./...` clean.
- 10 packages, 18 test files, ~8.4k lines of tests, ~250 test cases.
- `go test -race` clean on `api/v1`, `llm`, `db`, `scanner`.
- Live SMB proof: ffprobe analysed a real 8.3 GB MKV
  (`Гагарин.Первый.в.космосе.2013.BDRip.1080p.Rus.mkv`):
  matroska, 6490.8 s, 1080p WEBRip (86), h264 High 1920x1080, ac3 5.1 `rus`.

## Known watch items

- `TestSimklClient_SearchMovie_Success` failed once in a full `./...` run and has
  not reproduced in 4 subsequent runs (including under `-race`). No shared
  package-level state and no `t.Parallel`, so the cause is not obvious. Watch for
  recurrence rather than guessing at a fix.

## Storage mandate (CRITICAL)

The root filesystem `/` (1.8T) is at **100%** with only ~1.2G free. Nothing large may be
written to it. All at-scale storage is operator-configurable and defaults under
**`/mnt/DATA7TB/llm_catalog`** (6.4T free):

| Purpose | Default path | Config key |
|---|---|---|
| SQLite catalogue | `/mnt/DATA7TB/llm_catalog/data/movie_catalog.sqlite` | `storage.database_path` (fallback `database.path`) |
| Generated artwork | `/mnt/DATA7TB/llm_catalog/assets` | `storage.assets_root` (fallback `assets.root`) |
| Large scratch | `/mnt/DATA7TB/llm_catalog/tmp` | `storage.temp_dir` |

Go build cache and temp must also be redirected off the root device:

```sh
export GOCACHE=/mnt/DATA7TB/llm_catalog/gocache
export GOTMPDIR=/mnt/DATA7TB/llm_catalog/tmp
export TMPDIR=/mnt/DATA7TB/llm_catalog/tmp
```

Verified working (cold cache rebuild ~1m39s).

Disk growth is bounded: the tool never downloads whole films — ffprobe and ffmpeg
stream video over a loopback HTTP Range server — so only cover art, thumbnails and
frames are written, and all of them are regenerable and safe to delete.

- [x] Create the DATA7TB layout
- [x] Redirect GOCACHE/GOTMPDIR/TMPDIR and verify a clean build
- [ ] Wire `storage.*` config keys (agent: storage-config)
- [ ] Migrate existing `data/` + `assets/` to DATA7TB and restart the scan there
- [ ] Confirm root-fs consumers and clean only project-owned leftovers (agent: disk-forensics)

## Live scan audit (88 movies at time of check)

| Check | Result |
|---|---|
| Movies with poster + genres + cast | 83 / 88 (94%) |
| Enrichment complete | 83 / 88 (5 genuinely unmatched titles stay `partial`) |
| Versions with quality_label / video_codec / video_resolution / audio_tracks | 87 / 87 (100%) |
| Versions with container + duration > 0 | 87 / 87 (100%) |
| Versions with cover | 82 / 87 |
| `video_streams` rows | 87 video, 112 audio, 146 subtitle |
| `assets` rows | 82 cover, 82 thumbnail_low, 82 thumbnail_high, 870 frame |

The two `total_versions = 0` rows were mid-transaction at snapshot time.

## W9 — Live REST API smoke test: PASSED

All endpoints exercised against the live, partially populated catalogue:

| Endpoint | Result |
|---|---|
| `GET /health` | 200 `{"status":"ok"}` |
| `GET /api/v1/stats` | 200, counters match the DB |
| `GET /api/v1/movies?limit=1` | 200 |
| `GET /api/v1/search?q=gate` | 200, 10 matches |
| `GET /api/v1/provider-states` | 200, `deepseek-primary` = healthy |
| `GET /api/v1/movies/:id` | 200, 5.8 KB full detail (genres, cast, artwork) |
| `GET /api/v1/movies/:id/versions` | 200 |
| `GET /api/v1/versions/:id` | 200 |
| `GET /api/v1/versions/:id/streams` | 200, real stream rows |
| `GET /api/v1/covers/:id` | 200, `image/jpeg`, 411 KB |
| `GET /api/v1/movies/99999999` | **404** (was a silent 200) |
| `POST .../movies/99999999/reprocess` | **404** (was 200) |
| `POST .../movies/:id/reprocess` | 200, status `reprocessing_queued` |

### Cover resolution — honest finding

`assets.cover_size` defaults to `original`, and the scanner requests TMDB's
`/original/` poster path. Measured covers: 2000×3000, 1200×1600, 1000×1500,
760×1065. TMDB's `original` is whatever the uploader provided, so "2000×3000+"
cannot be guaranteed by us — the only way to appear to meet it would be to upscale,
which fabricates detail. We fetch original and store it unmodified; clients resize.
Thumbnails are generated at 120×180 (low) and 480×720 (high).

## Root-fs forensics verdict (read-only audit)

**The movie catalogue is not the cause.** The project lives on `/mnt/DATA1TB`
(2.0 G) and now stores its data on `/mnt/DATA7TB`; `/tmp` was clean of our files
after cleanup (~700 MB of our leftovers were removed, including one 471 MB
whole-movie temp download from the old code path).

Ranked root-fs consumers (not ours): `/home/milosvasic/Projects` 223 GiB,
`~/.local` 31 GiB, `/usr` 29 GiB, `~/Android` 17 GiB, `/var/log` 11 GiB (syslog.1
4.7 G + atop 2.5 G), `~/tmux` 10 GiB, `~/.cache` ~10 GiB, `/var/lib` 8.9 GiB,
`/swap.img` 8 GiB, `/opt` 5.1 GiB.

Unaccounted: `du`-visible root content is only ~330 GiB against 1.6 TiB used, so
~1.2 TiB is invisible to `du` — consistent with deleted-but-open files held by
root-owned daemons. Confirming that needs `sudo lsof -nP +L1 | sort -k7 -rn | head`.

During the audit another session pruned `~/.cache/claude-tmp`, taking root from
625 M free to ~230 G free. Nothing was deleted by us beyond our own artifacts.

### Actions I took / refused

- [x] Killed the orphaned `du`/`find` processes my own timeouts had left running
      (they burned CPU, no disk).
- [x] Removed only project-owned leftovers.
- [ ] NOT done deliberately: deleting `/var/log/syslog.1`, `~/.cache/part2-prove.*`
      (~75 G), pruning other projects' git worktrees. Those belong to other work on
      this machine and must be the operator's decision, not an autonomous agent's.

## Throughput workstream (in progress)

Measured baseline: **~2.4 movies/minute** per live scan. Unacceptable for the stated
"millions of titles" requirement.

**Measured after the parallel pipeline: 10.86 movies/min — a 4.5× speedup**
(bounded 240 s run in an isolated workspace on `/mnt/DATA7TB`, 44 movies / 44
versions catalogued, exit 124 = the deliberate cap). Confirmed again on the live
scan: **the worker pool raised throughput several-fold** with bounded concurrency and
ffprobe/ffmpeg processes**.

Frame sampling was separately measured and fixed: a 4.21 GB / 70 min fixture
served through a byte-counting range server went from **28.6 s / 277.3 MB** to
**6.5 s / 114.0 MB** (4.4× faster, 59 % less data read) by bounding the sampling
window instead of seeking across the whole runtime.

### Concurrency integrity (live, under the parallel pipeline)

| Check | Result |
|---|---|
| duplicate movies (title+year) | 0 |
| duplicate version fingerprints | 0 |
| duplicate version file paths | 0 |
| duplicate assets per (version, path) | 0 |
| dangling versions (missing movie) | 0 |
| data races / panics / ERROR-level log lines | 0 |

The only warnings are legitimate "not found in TMDB/OMDB" enrichment misses for
obscure titles, which correctly end up `enrichment_status = partial`.

Two independent causes being addressed in parallel:

1. **Sequential per-file processing.** `Scan()` parallelised across endpoints only;
   inside an endpoint every file was processed one at a time. Replaced with a
   bounded producer/consumer pipeline: parallel directory listings bounded by
   `max_concurrent_listings`, and a worker pool for file processing sized by
   `scanner.worker_count` (default 8, overridable, capped at `runtime.NumCPU()`).
   Safety invariants: `s.dbMu` still serialises write transactions, `s.llmMu`
   still serialises LLM calls, each file enters the queue exactly once, a
   consumer error never aborts the pool, and every goroutine is joined before
   `Scan` returns. Verified with `go test -race ./internal/scanner/` (clean) and
   7 new pool tests covering exactly-once processing, bounded concurrency,
   error isolation, producer errors, and prompt cancellation with no goroutine
   leak.

2. **Likely dominant per-file cost: frame extraction seek depth.**
   `ffmpeg -vf fps=1/30 -frames:v 10` samples the *whole* runtime, so on an 8 GB
   MKV it seeks progressively deeper through the file over SMB range reads. Being
   measured and, if confirmed, replaced with sampling confined to the opening
   portion of the film.

## CI moved to the development host (operator directive)

Hosted pipelines are forbidden: **`.github/` has been deleted** and no
`.gitlab-ci.yml` exists. CI now runs locally via `scripts/ci-local.sh` + `make ci`
(build, vet, gofmt, shellcheck, tests, optional `--race` and `--phase1`).
`--phase1` needs a live SMB share, is off by default, and must never be reported
as a pass when skipped.

## Lint scope decision (vendored submodule)

`lsp` occasionally reports 4 markdown findings in
`submodules/constitution/docs/Issues.md`. That file is:

- inside a **pinned third-party git submodule** (`.gitmodules`, HEAD `2c0b3ad1`),
- **machine-generated** by that project's own tooling
  (`scripts/validation/…`), and
- verified pristine: `git -C submodules/constitution status --short` is empty and
  `git diff --stat` inside it is empty.

Editing it would dirty the parent repo's submodule pointer and be overwritten on
the next upstream sync, so the resolution is to exclude vendored content from our
lint surface rather than rewrite another project's generated documentation. That
is configured in `.pi-lens.json` (`ignore: ["submodules/**", …]`). A fresh
workspace scan then reports 42 project files and **0 error diagnostics**; the
residual finding is a stale record from a scan that ran before that config
existed.

## Bugs found by auditing a development library

Auditing the populated catalogue surfaced three defects that unit tests alone had
not caught, because each needed real-world data distribution to become visible.

1. **Quality labels were inverted for most of the library.** `CalculateQuality`
   required `height >= 1080` to classify 1080p, but a 2.39:1 1080p release is
   1920×800..816. Result: letterboxed 1080p was widely mislabelled as `720p`, with only a
   1080p — the inverse of the true distribution. Now classified by width with
   tolerance; a clean re-scan produces a 1080p-dominant distribution.
   Regression: `TestCalculateQuality_Letterboxed1080p`.

2. **Versions could be marked complete before they were built.** The version row
   was written `processing_status='complete'` in phase 2, while streams, assets and
   subtitles are written in phase 3. A failed phase 3 left a "complete" version
   with metadata but zero `video_streams` rows, and the rescan dedupe then skipped
   it forever. 31 versions were in exactly that state. The row is now created
   `pending` and flipped to `complete` inside the phase-3 transaction, so failures
   are retried instead of silently trusted. Added `db.UpdateProcessingStatusTx`.
   Regression: `TestProcessingStatus_OnlyCompleteAfterPhase3`.

3. **A "no match" answer cooled the provider down.** `enrichWithTMDB` returned a
   plain error for "no results" and the enricher recorded *any* error as a
   provider failure, so ordinary misses for obscure titles accumulated until the
   health cooldown tripped — after which unrelated titles were enriched with no
   provider attempt at all (`TMDB provider not ready … skipping`). Now an
   `errNotFound` sentinel distinguishes a healthy empty answer from a real fault;
   OMDB's `Response="False"` payloads are classified so `Movie not found!` is
   not-found while `Invalid API key!` / `Request limit reached!` stay failures.
   Verified live after the fix: TMDB and OMDB stayed `healthy` with 0 failures.
   Regressions: `TestOMDBStatusError_Classification`,
   `TestEnricher_NotFoundDoesNotCoolDownProvider`, and the counter-test
   `TestEnricher_ServerErrorStillCountsAsFailure`.

Because fixes 1 and 2 change the meaning of already-written rows, the database was
reset and rebuilt with the final binary rather than patched in place — the three
defects are indistinguishable from correct data once stored.

## Progress snapshot

| Metric | Value |
|---|---|
| Movies catalogued | 682 |
| Versions | 878 |
| Assets (covers/thumbnails/frames) | 10,390 |
| Video streams (video/audio/subtitle) | 2,394 |
| Subtitles | 341 |
| Enrichment complete / partial | 604 / 78 (89 % complete) |
| Quality label spread | 1080p 592, SD 175, 720p 102, 4K 1 |
| Storage location | `/mnt/DATA7TB/llm_catalog` (root FS recovered to ~500 G free) |

Provider health after the hardening: `tmdb`, `omdb`, `llm`, `deepseek-primary` all
`healthy` with 0 consecutive failures; `trakt`, `watchmode`, `simkl` `auth_failed`
with a single recorded failure each (contained, not thrashing).

## Workstreams from the hardening cycle (historical)

These agents ran during the 2026-12-03 hardening cycle and are finished; the table is kept
as a record of what was delegated, not as a statement of current activity.

| Agent | Scope | Purpose |
|---|---|---|
| provider-fix | `internal/metadata/{trakt,watchmode,simkl}.go` | Fix the 404/412 request contracts so those three integrations actually return data |
| docs-final | markdown only | Re-sync docs with tiered acceptance, not-found semantics, terminal 4xx cooldowns, version lifecycle, width-based labels |
| code-review | read-only | Independent adversarial review of the whole Go codebase |
| live-verify | read-only | Data-quality audit of the live catalogue + full REST API exercise |

## Provider architecture workstream

Feature spec, plan and task list: `specs/001-provider-sdk-architecture/`.

### Contract-first layer
- [x] `pkg/provider`: `Identity`, `Kind`, `Capability`, `Health`, `Query`, `Ref`,
      `Candidate`, `Record`, `Availability`, `Artwork` and one interface per capability
- [x] `Registry.Register` rejects empty ids, duplicate ids, unknown capabilities, and
      capabilities declared but not implemented (`Implements`) — 16 cases in
      `pkg/provider/registry_test.go`
- [x] `ByCapability` returns enabled providers ordered by `priority` then `id`,
      deterministic across calls (`TestByCapability_IsDeterministicAcrossCalls`)
- [x] `SetEnabled`/`SetPriority` persist before mutating memory, and a store failure
      leaves memory untouched (`TestSetEnabled_StoreFailureLeavesMemoryUntouched`)
- [x] `Load` applies persisted overrides and ignores ids no longer in the build
- [x] Concurrent register/enable/select is race-safe
      (`TestRegistry_ConcurrentRegisterEnableAndSelect`)

### Built-in providers
- [x] Seven adapters wrapping the existing `internal/metadata` clients, mapping types only
- [x] `DefaultRegistry(cfg, healthFn, …)` with priority constants 10/20/30/40/50/60/100
- [x] A provider whose config cannot reach it is registered disabled with an actionable
      reason, not omitted
- [x] Simkl registered disabled unconditionally with a reason naming the setting to fix
- [x] Same-`Config` wiring, incl. the LLM chat executor option — 16 cases in
      `internal/providers/register_test.go`

### Runtime wiring
- [x] `internal/providerruntime.RegisterDefaults` re-registers the built-ins into the
      store-backed registry — 7 cases in `internal/providerruntime/registry_test.go`
- [x] `cmd/api-gin` registers the seven built-ins and loads overrides before serving
- [x] `cmd/catalog` builds the same registry and installs
      `enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))` —
      3 cases in `internal/metadata/enrichment_gate_test.go`
- [x] `catalog providers list|enable|disable|priority`
- [ ] Enrichment **order** read from `Registry.ByCapability` instead of hard-coded stages

### HTTP + persistence
- [x] `GET /api/v1/providers` (enabled and disabled, ordered priority then id)
- [x] `GET /api/v1/providers/{id}` — unknown id is a 404
- [x] `PATCH /api/v1/providers/{id}` — `enabled` and/or `priority`, 400 on a body with
      neither, 500 and no in-memory change when the write fails
- [x] `health.reason` never empty for an unusable provider
- [x] Additive only: `/health` and `/api/v1/provider-states` keep their shapes
- [x] 13 handler cases in `internal/api/v1/providers_test.go`
- [x] `provider_settings` with nullable `enabled`/`priority`, idempotent UPSERT and
      partial-update `COALESCE` — 9 cases in `internal/db/provider_settings_test.go`

### Out-of-process providers
- [x] Protocol v1: newline-delimited JSON over a Unix socket, 1 MiB line cap, per-call
      timeout, protocol-violation and `ErrUnsupported` error types
- [x] `plugin.Client` presents a socket-backed provider as `provider.Provider`
- [x] Reference `plugin.Serve` server
- [x] Reusable `plugin.Suite`, run against a compiled plugin subprocess over a
      real socket, including hostile cases (id mismatch, oversized line, hung call,
      absent socket)
- [x] A configuration key and loader that install an external provider, and list it as
      `source: external` in the API (FR-008) — `external_providers` in `internal/config`,
      `RegisterExternal` in `internal/providerruntime`, called from the tail of
      `RegisterDefaults` so the built-in duplicate check covers externals too
- [x] A provider that cannot be loaded is registered as an unusable entry with the socket and
      the failure in its health reason, instead of being skipped or failing startup
- [x] `provider.HealthUnavailable` (`unavailable`) — registered but cannot be used — kept
      distinct from `HealthDisabled`, which records an operator's decision
- [x] `provider.AllHealthStates()` + `provider.HealthState.Valid()` as the single health
      vocabulary, replacing three inline copies (`pkg/plugin/client.go`,
      `pkg/plugin/conformance.go`, `cmd/catalog/plugin.go`)
- [x] `catalog plugin verify --socket <path>` — ten named conformance checks over the wire,
      exit non-zero on any failure
- [x] `catalog plugin scaffold <dir> --language go|python` — runnable skeleton that passes
      `verify` unedited; refuses a non-empty directory without `--force`
- [x] `docs/providers/plugin-protocol.md` — normative protocol v1, 762 lines
- [x] `examples/providers/python/` — stdlib-only reference provider; CI starts it and holds it
      to the same suite, failing rather than skipping when `python3` is absent
- [ ] Gating plugin results through the same acceptance rules as built-ins — those rules
      live in `internal/metadata` and do not consume `pkg/provider` providers today
- [ ] Call a registered external provider during a scan. It is loaded, listed with
      `source: external`, ordered by priority and reachable through
      `catalog providers probe <id>`, but the enricher's stages are hard-coded and never query
      `Registry.ByCapability`. This is what stands between "installed" and "used"

### SDK
- [x] `sdk.New` + `Movies`, `Versions`, `Providers`, `Assets` services; `*APIError` with
      a status code and `IsNotFound`
- [x] 45 cases: 42 wire-level `sdk_test.go` cases against `httptest` servers, plus the
      import-scope check in `doc_test.go`
- [x] `cmd/smoketest` exercises every SDK call against a running instance
- [ ] `cmd/smoketest` wired into a gate (needs a live server + populated catalogue), and a
      recorded live PASS in the work log

### Simkl
- [x] `tools/simklfixture` handlers + `cmd/devsimkl` process
- [x] `docker-compose.dev.yml` profile `simkl-fixture`, loopback-bound, with a healthcheck
- [x] Real `SimklClient` driven against the fixture: resolve, fetch, healthy no-match,
      rejected credential — 3 cases in `internal/metadata/simkl_fixture_test.go`
- [x] `docs/providers/simkl.md` with the operator procedure and the local-boot steps
- [ ] Live success against `api.simkl.com` — blocked on a real Simkl application key
      (operator action)

### Specification tooling
- [x] SpecKit 1.0.7 initialised: `.specify/` (constitution at
      `.specify/memory/constitution.md`) and `.claude/skills/speckit-*`
- [x] SuperSpec extension v1.0.2 with `speckit.superspec.{status,brainstorm,tasks,execute,review}`
- [x] `specs/001-provider-sdk-architecture/{spec,plan,tasks}.md`
- [ ] `tasks.md` still shows 44 unchecked boxes for work that has landed; reconcile it
- [x] `specs/002-external-provider-sdk/{spec,plan,tasks}.md` + `progress.yml`
- [x] `specs/003-machine-readable-api-contract/spec.md` + `progress.yml`

### Feature 002 — external provider SDK (runtime loading)

See `specs/002-external-provider-sdk/progress.yml` for phase-level status and evidence.

- [x] Config section, runtime loading, `source: external`, unusable-entry isolation
- [x] `catalog plugin verify` / `catalog plugin scaffold`
- [x] Normative protocol document, Python reference provider in CI
- [x] Live: listed as `external`, probe returns candidates, 10/10 conformance against the real
      Python process, startup survives a dead socket with `state=unavailable`
- [ ] SC-002 as written ("observably called during enrichment") — demonstrated with
      `catalog providers probe`, not with enrichment, because enrichment does not consult the
      registry yet
- [ ] SC-006 (disabling stops enrichment calls) — proven at the enrichment-gate and API level
      and by the API persisting the switch; not observed across a full scan, because `rescan`
      skips unchanged files so most of the catalogue never reaches a provider either way
- [ ] SC-007's full rescan of both SMB endpoints was not re-run for this feature: the change is
      additive and off by default, but the criterion as written is unmet
- [ ] `specs/002-external-provider-sdk/tasks.md` boxes are unreconciled (W22)

### Feature 003 — machine-readable API contract (in flight)

Spec approved; `progress.yml` created. Implementation is being carried out by another
workstream in the same tree (`internal/apicontract/`, untracked at the time of writing), so this
backlog records the spec's open criteria rather than a status that would go stale in minutes.

- [x] `specs/003-machine-readable-api-contract/spec.md`
- [ ] `tasks.md` does not exist yet; the plan of record is the spec's FR/NFR list
- [ ] Route-inventory drift check, OpenAPI document, response-shape validation, SDK cross-check
- [ ] `docs/` pointing at the contract instead of duplicating field tables (FR-005)

## Known gaps (honest)

- `trakt` and `watchmode` contribute data (both issued valid requests at the last live
  scan); `simkl` is blocked on a real application key, not on code. Fanart.tv artwork is
  fetched but never records provider health.
- `fcm-router` (the free-model LLM fallback) points at `localhost:19280`, which is not
  running on this host; it stays in cooldown. DeepSeek is unaffected.
- Phase 2 clients do not exist. FTP/NFS/HTTPS/WebDAV endpoints are future work.
- An out-of-tree provider **is** installed by configuration now, but a scan does not call it:
  the enrichment stages in `internal/metadata` do not import `pkg/provider`. Until they do, an
  external provider is listed, ordered and probeable (`catalog providers probe <id>`) and
  nothing more, and its results are not gated by `acceptMovie`.
- Registry priority is persisted and visible but not obeyed by a scan — only enablement
  crosses into enrichment today.


## Independent review cycle — findings and disposition

A fresh-eyes review of the whole codebase produced 17 numbered findings. All
critical/high items are now fixed and verified; the review also confirmed several
suspicious-looking areas were actually correct (worker-pool lifecycle, ServeMedia
traversal safety, `DeleteOrphanMovies`, `describeAsset` guards, schema idempotency,
and the LLM retry request reuse).

| # | Finding | Disposition |
|---|---|---|
| 1 | Poster URL double-prefixed (cover art broken catalogue-wide) | **Fixed** — `posterURL` idempotent; verified live: 0 failures, 40/40 covers |
| 2 | `enrichWithTMDB` result shadowed (`:=`), discarding TMDB data on every fallback | **Fixed** |
| 3 | Provider-state read-modify-write unserialised (counters/cooldown corrupted) | **Fixed** — mutex + `MutateProviderState`; 24×8 concurrency test |
| 4 | `opencvCrossCheck` probes a share-relative path (always fails) | **Fixed** — removed dead probe (agent) |
| 5 | ffmpeg without context (worker hangs on a stalled share) | **Fixed** — `CommandContext` + 5min/1min bounds |
| 6 | `cmd/api` DSN missing `busy_timeout` (reads 500 during a scan) | **Fixed** |
| 7 | `/artwork` served arbitrary DB paths (`c.File`) | **Fixed** — `resolveLocalAsset` confines to assets root |
| 8 | Unvalidated `?size=` width + unbounded resize cache | **Fixed** — clamp 16..2000, timeout, capped cache |
| 9 | `ReleaseDate[:4]` panics a worker goroutine | **Fixed** — length-guarded |
| 10 | No `UNIQUE(file_path)` on versions (duplicate rows on re-tag) | Documented — not applied (needs a data migration plan) |
| 11 | `total_versions` incremented on upsert, contradicting the derived rule | **Fixed** — increment removed |
| 12 | Duplicated cooldown logic between `db` and `llm` | Documented — `llm` copy is the one reached |
| 13 | `1 << (n-1)` backoff overflow at n ≥ 64 | **Fixed** — exponent capped |
| 14 | `validateMovie` demands a literal TMDB image host | Superseded by tiered acceptance |
| 15 | Rate limiter unlocks around `Sleep` (bursts) | Open |
| 16 | v1 handlers miss `rows.Err()` after iteration | Open |
| 17 | `gin.H{"error": err.Error()}` leaks SQL text | Open |

## Final rebuild — dataset produced entirely by the fixed code

A fresh `reset-db` + full scan of both endpoints (`scan complete processed=872
skipped_disc_internal=4 skipped_unidentified=5`) produced:

| Metric | Before fixes | After rebuild |
|---|---|---|
| Movies | included junk rows | **none** |
| Versions | included duplicate rows | **none** |
| `year = 0` movies | present | **none** |
| Numeric-only titles | present | **none** |
| `BDMV`/`.m2ts` versions | present | **none** |
| `analyzed_at` populated | none | **all except genuinely unreadable media** |
| Duplicate `(movie_id, file_path)` | 13 | **0** |
| Duplicate `(version_id, path)` assets | 0 | **0** |
| Enrichment complete | 605 | **604 (89.5%)** |
| Assets (all with sha256) | 10,565 | **10,581** |
| Video streams | 2,426 | **2,391** |
| trakt / watchmode contributing | no (404) | **yes, both, including streaming availability** |

The single unanalysed version is a genuinely unreadable file
(`ffprobe: Invalid data found when processing input`); `analyzed_at IS NULL` is the
supported marker for that state, so no separate status was invented for it.

The scan now reports its skip counters (`skipped_disc_internal`, `skipped_unidentified`),
so disc chunks and unidentifiable files are observable instead of silently catalogued.

## Decisions made autonomously

- Scan depth: analyse **every** video (operator decision). The previous 500 MB
  guard is gone because analysis and frames now stream over HTTP Range.
- Git history intentionally **not** rewritten (operator decision). Credentials that
  leaked into history must be rotated by the operator; the tracked tree is clean.
- `assets/`, `data/`, `bin/`, `config.yaml`, `llm.yaml`, `fcm`, `tmp_*/` are
  git-ignored. `catalog-scan` is hand-written source and stays versioned.
- Empty leftover dirs (`internal/search`, `internal/validation`, `internal/api`
  root) removed — they contained no files.

## Open findings (recorded, deliberately not fixed)

- [x] ~~Vanished-file reconciliation~~ — WITHDRAWN, the premise was false. The file is
      present on the share (8.29 GB) and lists correctly; the skip came from the
      fingerprint-dedupe gate, not from a missing file. The real defect was that unchanged
      skips were logged at Debug and omitted from the summary, so a correctly skipped file
      looked like a vanished one. Fixed: `skipped_unchanged` is now counted and reported.
- [ ] Simkl live completion (deferred by operator): needs a real Simkl application key.
      Everything except `api.simkl.com` itself is now exercised against
      `submodules/simkl-service`.
- [ ] `fcm-router` points at localhost:19280, which is not running. DeepSeek primary covers it.
