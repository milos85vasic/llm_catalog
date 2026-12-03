# Operations

## Commands (via bash wrapper)

`catalog-scan` is a hand-written bash wrapper (versioned — it is source, not a build artifact). It builds the CLI binary to `./catalog` at the repository root when that binary is missing, then `exec`s the command with the remaining arguments forwarded verbatim — so the binary's exit code becomes the wrapper's, and signals such as `^C` reach it directly. Every command the Go binary implements is reachable from the wrapper, including `paths`.

```bash
# Initial full scan of all configured endpoints
./catalog-scan scan

# Efficient rescan — only new/changed titles
./catalog-scan rescan

# Delete database and start over
./catalog-scan reset-db

# Show catalogue summary
./catalog-scan status

# Print the resolved storage paths (database, assets, temp, logs, state, base)
./catalog-scan paths

# Show version
./catalog-scan version

# Wrapper help (also: ./catalog-scan <command> --help)
./catalog-scan help

# Rebuild ./catalog first, then run a command — needed after any Go change,
# because the wrapper only builds when the binary is missing
./catalog-scan --rebuild scan
```

The same commands work directly: `./catalog scan`, or via `go run ./cmd/catalog scan`. Each command loads `config.yaml` from the current working directory, so run it from the repository root.

`status` prints movie count, version count, the number of configured endpoints and one line per endpoint (`id`, `type`, `root`). It prints all configured endpoints, including disabled ones.

`paths` prints the storage the binary actually resolved — see [Resolving storage paths](#resolving-storage-paths-catalog-paths).

## API Server

The REST API is a separate binary. There are two servers; both read `CATALOG_API_ADDR` and default to `:8080`, so only one can run at a time.

```bash
# Canonical Gin Gonic server (/api/v1/*, h2c HTTP/2)
go build -o bin/api ./cmd/api-gin && ./bin/api

# Legacy net/http server (/api/* without v1, on-demand cover resizing)
go build -o bin/api-legacy ./cmd/api && ./bin/api-legacy

# Different port
CATALOG_API_ADDR=:9090 ./bin/api
```

The API is read-only apart from `POST /api/v1/movies/{id}/reprocess`. Nothing in the API triggers a scan.

## Rescanning Strategy

1. The scanner walks each enabled endpoint recursively.
2. For each video file it computes a fingerprint.
   - With `scanner.fast_scan: true` the fingerprint is a local SHA-256 of `path|size|mtime` — the file is never read.
   - With `fast_scan: false` the file content is hashed over SMB, which is much slower but detects same-size/same-mtime edits.
3. It compares that fingerprint against `scan_state` for the same path.
4. A file is skipped when the fingerprint is unchanged **and** its version `processing_status` is `complete`.
5. A file is also skipped when the same fingerprint already exists on a `complete` version elsewhere in the catalogue (cross-endpoint dedupe).
6. Only new, changed, or incompletely-processed files go through analysis, metadata enrichment and asset generation. A version left in `pending` by an interrupted run is therefore retried, not trusted.

Only `./catalog-scan rescan` performs change detection. `./catalog-scan scan` re-processes every file it finds.

## What Happens Per File

For every video file that is not skipped, in order:

1. **ffprobe analysis** over a loopback HTTP range server — container, duration, bitrate, all streams, HDR detection, quality label/score. A probe failure is logged as a warning and the file is still catalogued without analysis fields.
2. **Filename parsing** with a confidence score.
3. **Identification** — if confidence is at or above `scanner.metadata_confidence_threshold`, enrichment proceeds with the parsed title. Otherwise the ffprobe `format_tags` cross-check runs first, and only if that also falls short is the LLM asked. Enrichment itself is TMDB, then OMDB on failure.
4. **Assets** — cover download, thumbnails, and (if `generate_video_thumbnails`) frames. Frames are read by ffmpeg through the loopback range server, so there is no size cap and no local copy of the video; sampling is bounded to an opening window of at most 120 s (10 frames), so it never reads the whole runtime.
5. **Three short transactions**, not one: (a) the movie upsert, (b) the version row with analysis fields — inserted as `processing_status = 'pending'` — and (c) `video_streams` rows, `assets` rows, subtitle rows and matches, the `scan_state` fingerprint, the derived `total_versions`, and finally the flip to `processing_status = 'complete'`. That flip happens inside transaction (c), so `complete` means the streams, assets, subtitles and scan state were committed in the same transaction — a version is never marked complete before its rows exist. Cover/frame generation happens between (b) and (c), outside any transaction, so the SQLite write lock is never held across a download or an ffmpeg run. A run that dies before (c) commits leaves a `pending` version (retried by the next scan) or, if it dies before (b), a version-less movie — reclaimed by `db.DeleteOrphanMovies`, which runs at the start of every `Scan`.

A failed analysis or asset step never aborts the movie; each is a warning.

## Starting Over (Empty DB)

```bash
./catalog-scan reset-db
./catalog-scan scan
```

`reset-db` deletes all rows from every table — `video_streams`, `subtitle_version_matches`, `assets`, `subtitles`, `movie_versions`, `movies`, `scan_state`, `scan_logs`, `provider_events`, `provider_state` — inside one transaction, in child-before-parent order. It does not delete files under `assets/`; those become orphans until a subsequent scan overwrites them.

## Re-processing a Single Movie

```bash
curl -X POST http://localhost:8080/api/v1/movies/123/reprocess
```

This resets every version of that movie to `processing_status = 'pending'` (clearing `analyzed_at`) and the movie to `enrichment_status = 'pending'`, then returns immediately. It does not analyse anything itself — run `./catalog-scan scan` (or `rescan`) afterwards to redo the work.

## Provider Health

Every provider call is gated on `provider_state`. The four states and what each means for a scan:

| State | Effect |
| --- | --- |
| `healthy` | Called normally. Set by a successful call *and* by a not-found answer |
| `cooling_down` | Skipped entirely until `cooldown_until` — no HTTP call, no retry storm |
| `testing` | Declared and tolerated; never entered today, because the test-call helpers have no callers |
| `auth_failed` | Skipped for 24 h, then auto-reset by `IsProviderReady` and retried |

When a provider starts failing:

- A **transient** fault moves it to `cooling_down` with `cooldown_until = now + base << (consecutive_failures-1)` seconds, capped at 300 s.
- Base cooldown is 1 s for metadata providers and `deepseek`, 5 s for `llm`.
- A **terminal** fault — `400`, `401`, `403`, `404`, `412`, `422` — means the request or credential is wrong and cannot heal mid-scan. Those set `auth_failed` with a full 24-hour cooldown instead of an exponential backoff that keeps retrying a broken endpoint. `401`/`403` are credential faults; `400`/`404`/`412`/`422` are request-contract faults. Fixing the config does *not* shorten the window — wait it out or clear the row by hand.
- A **not found** answer is not a failure: `errNotFound` makes the enricher record a *success*, so a run of obscure titles cannot cool a working provider down for the rest of the scan. OMDB `Movie not found!` / `Incorrect IMDb ID.` count as not-found; `Invalid API key!` / `Request limit reached!` remain failures.
- Every transition is appended to `provider_events` — in practice `state_transition`, `cooldown_start` and `admin_notified` only.

Inspect live state:

```bash
curl -s http://localhost:8080/api/v1/provider-states | jq
```

```sql
-- Who is currently blocked, and until when?
SELECT provider_name, state, cooldown_until, consecutive_failures
FROM provider_state WHERE state != 'healthy';

-- Cumulative token spend per provider (LLM providers only — see Known gaps)
SELECT provider_name, total_requests, total_tokens, total_failures, total_auth_failures
FROM provider_state ORDER BY total_tokens DESC;

-- Recent state changes
SELECT created_at, provider_name, event_type, old_state, new_state, error_message
FROM provider_events ORDER BY id DESC LIMIT 50;

-- A version that never finished: interrupted run, retried on the next scan
SELECT id, movie_id, file_path, processing_status
FROM movie_versions WHERE processing_status != 'complete';
```

## Error Handling & Recovery

- **SMB dial/mount failure:** retried `endpoint.retry_count` times (default 3) with a fixed `endpoint.retry_delay_seconds` sleep (default 5 s) per attempt, then the endpoint's scan aborts with an error. There is no reconnect-and-resume: a mid-scan connection loss fails that endpoint, and the next `rescan` starts from the top with change detection skipping everything already catalogued.
- **API rate limits:** per-provider token bucket from `rate_limit_per_second`, plus cooldown/backoff in `provider_state`.
- **Corrupted or unreadable video:** ffprobe error logged as a warning, movie catalogued without analysis fields.
- **LLM provider failure:** recorded in `provider_state`, then the next enabled provider by `quality_score` is tried.
- **Database write errors:** the failing per-file transaction is rolled back and the file is logged as a warning (`failed to process video file`) — one bad file never abandons the rest of the library. The run only aborts with `scan failed: ...` when the walk or the endpoint itself fails (dial/mount, listing error).
- **Missing cover / frame generation failures:** logged as warnings, the version is still written.

## Logging

`cmd/catalog` and both API servers use the standard `slog` default logger, which writes human-readable text to **stderr**. Nothing currently installs a file handler, so:

- `logging.output` (`<base_dir>/logs/catalog.log` by default) is not written by the binary.
- `logging.rotate_max_size_mb` and `logging.rotate_max_backups` are not applied.
- To keep a log, redirect stderr yourself and keep it on the data volume, e.g. `./catalog-scan scan 2>&1 | tee -a /mnt/DATA7TB/llm_catalog/logs/catalog.log`.

Scan errors are **not** written to the `scan_logs` table: `db.LogScanEvent` exists but has no callers today.

## Disk Layout & Git Versioning

Live data lives under `storage.base_dir` (default `/mnt/DATA7TB/llm_catalog`), **outside** the repository — see [Disk Layout and Disk-Safety](#disk-layout-and-disk-safety). The repository only ever holds code and templates:

- **Committed:** source code, `catalog-scan` wrapper, docs, `config.yaml.example`, `llm.yaml.example`, `assets/.gitkeep`.
- **Git-ignored:** `config.yaml`, `llm.yaml`, the legacy in-repo `data/`, `assets/*` (everything except `.gitkeep`), `logs/`, `*.log`, `bin/`, the built `./catalog`, `./api` and `./api-gin` binaries, and `fcm` (a locally specific helper script that may embed keys).

Assets are generated locally and are regenerated from provider metadata plus source media. Downloading or committing obtained media is forbidden: the repository must stay free of obtained content and of anything specific to one operator's library. Only `assets/.gitkeep` is versioned, so the directory survives a clone. Assets written at runtime go to `<base_dir>/assets/` (default `/mnt/DATA7TB/llm_catalog/assets`), not to the in-repo `assets/`.

## Disk Layout and Disk-Safety

Everything the tool grows lives under **one operator-configurable base directory**, `storage.base_dir`, which defaults to:

```text
/mnt/DATA7TB/llm_catalog
```

Layout under that base:

```text
<base_dir>/
  data/                       SQLite catalogue + WAL/SHM            <-- the only irreplaceable file
    movie_catalog.sqlite
  assets/
    covers/                   downloaded TMDB/Fanart artwork
    thumbnails/               generated JPEG/PNG/webp derivatives
    frames/                   extracted representative video frames
  state/scan_state.json       incremental rescan state
  logs/                       rotated logs (when a file handler is installed)
  tmp/                        large scratch space (storage.temp_dir)
  gocache/                    (optional) Go build cache, see below
```

### Never write large data to the root filesystem

The root filesystem on the reference workstation has filled to 100 % before, and a full disk breaks SQLite writes, asset generation, and the Go build cache rather than just one build. Treat free space as something that can disappear mid-run and never plan to use it. Rules:

- Do **not** point `storage.base_dir`, `database.path`, or `assets.root` at the repository, `$HOME`, `/tmp`, `/var`, or `/` — `validate()` logs a loud warning for `/tmp`, `/` and system directories, but it will not stop you.
- Nothing in the repo (`./data`, `./assets`, `./logs`) is used for large data once the `storage` section is set.
- **Go build cache and temp files must also be redirected** or builds fail on a full root:

```bash
export GOCACHE=/mnt/DATA7TB/llm_catalog/gocache
export GOTMPDIR=/mnt/DATA7TB/llm_catalog/tmp
export TMPDIR=/mnt/DATA7TB/llm_catalog/tmp   # also applies to ffmpeg/scan scratch
go build ./...
```

Set the three variables in your shell profile (or a wrapper) so every build and every long scan inherits them. `TMPDIR` matters at runtime too: it must equal `storage.temp_dir` so transient extraction files never land on the root disk.

### Growth is bounded: no whole-film buffering

The tool never downloads or buffers a complete film. Video is **streamed** to `ffprobe`/`ffmpeg` over a loopback HTTP `Range` server that reads directly from the SMB endpoint, so analysis and frame extraction consume no persistent disk. Persistent growth is therefore limited to:

- **cover art** (one original-resolution poster per movie, plus alternates),
- **thumbnails** (derived from covers),
- **frames** (a handful of stills per video, sampled per `assets.frame_sample_interval_seconds`).

Everything in `assets/` is **regenerable** — cover art is re-downloadable from TMDB/Fanart.tv and frames can be re-extracted — so the whole `assets/` tree is safe to delete to reclaim space. Only `<base_dir>/data/movie_catalog.sqlite` is irreplaceable (losing it means a full rescan, not lost media).

### Resolving storage paths (`catalog paths`)

Storage is configurable, so no script should assume `./data/`. `catalog paths` (or `./catalog-scan paths`) loads `config.yaml`, applies the same precedence rules as every other command, and prints the resolved locations as shell-friendly `KEY=value` lines on stdout:

```bash
$ ./catalog paths
CATALOG_DB_PATH=/mnt/DATA7TB/llm_catalog/data/movie_catalog.sqlite
CATALOG_ASSETS_ROOT=/mnt/DATA7TB/llm_catalog/assets
CATALOG_TEMP_DIR=/mnt/DATA7TB/llm_catalog/tmp
CATALOG_LOGS_DIR=/mnt/DATA7TB/llm_catalog/logs
CATALOG_STATE_FILE=/mnt/DATA7TB/llm_catalog/state/scan_state.json
CATALOG_STORAGE_BASE=/mnt/DATA7TB/llm_catalog
```

The values are absolute and fully defaulted. Any non-fatal storage warnings (a path under `/tmp`, `/`, or a system directory) are written to **stderr**, so `$(...)` capture stays clean. The command reads nothing else and writes nothing.

`test_phase1.sh` consumes it directly: `resolve_paths()` runs `catalog paths` and reads `CATALOG_DB_PATH`, `CATALOG_ASSETS_ROOT`, `CATALOG_TEMP_DIR` and `CATALOG_LOGS_DIR`, falling back to the legacy in-repo paths only if the binary produces nothing. That is why the suite operates on the same database the scanner uses instead of a hardcoded `./data/movie_catalog.sqlite` — it once silently tested the wrong file.

```bash
# Feed the resolved paths into your own shell
while IFS='=' read -r key value; do export "$key=$value"; done < <(./catalog-scan paths)
```

### Relocating storage

Change `storage.base_dir` to move every derived path at once, or override a single component. Precedence, most specific first:

| Location | Precedence |
|---|---|
| catalogue DB | `database.path` → `storage.database_path` → `<base_dir>/data/movie_catalog.sqlite` |
| asset tree | `assets.root` → `storage.assets_root` → `<base_dir>/assets` |
| logs | `logging.output` → `<base_dir>/logs/catalog.log` |
| rescan state | `rescan.state_file` → `storage.state_file` → `<base_dir>/state/scan_state.json` |
| scratch | `storage.temp_dir` → `<base_dir>/tmp` |
| base | `storage.base_dir` → `/mnt/DATA7TB/llm_catalog` |

The legacy values `./data/movie_catalog.sqlite`, `./assets`, `./logs/catalog.log` and `./data/scan_state.json` are treated as **“not set”**, so an untouched `config.yaml` follows the `storage` section automatically. Relative paths resolve against the current working directory and are then made absolute; a leading `~` expands to `$HOME`. `validate()` resolves defaults but creates nothing — directory creation belongs to the DB and asset layers.

See [configuration.md](configuration.md#storage) for the full key reference.

## Backup & Restore

The catalogue is a single SQLite file plus the assets tree:

```bash
# Paths from the storage section by default
BASE=/mnt/DATA7TB/llm_catalog

# Consistent copy while the scanner is not running
cp "$BASE/data/movie_catalog.sqlite" "$BASE/data/movie_catalog.$(date +%F).bak"
tar -czf "$BASE/assets-$(date +%F).tar.gz" -C "$BASE" assets

# Restore
cp "$BASE/data/movie_catalog.2026-01-01.bak" "$BASE/data/movie_catalog.sqlite"
```

Back up `data/movie_catalog.sqlite` before anything that rewrites the catalogue. Losing `assets/` is recoverable — the cover and thumbnail files reappear on the next run that processes those movies. Losing `data/movie_catalog.sqlite` means a full rescan.

The database runs in **WAL mode unconditionally** (`db.Open` sets `_pragma=journal_mode(WAL)` in the connection string; the `database.wal_mode` key is parsed but never read). A live database therefore has two companions, `movie_catalog.sqlite-wal` and `movie_catalog.sqlite-shm`, and recent commits may exist *only* in the `-wal` file. Either copy all three together while the scanner and API are stopped:

```bash
BASE=/mnt/DATA7TB/llm_catalog
cp "$BASE/data/movie_catalog.sqlite"     "$BASE/data/movie_catalog.$(date +%F).bak"
cp "$BASE/data/movie_catalog.sqlite-wal" "$BASE/data/movie_catalog.$(date +%F).bak-wal"
cp "$BASE/data/movie_catalog.sqlite-shm" "$BASE/data/movie_catalog.$(date +%F).bak-shm"
```

…or checkpoint first so everything is folded into the main file, then copy that one file:

```bash
sqlite3 "$BASE/data/movie_catalog.sqlite" 'PRAGMA wal_checkpoint(TRUNCATE);'
cp "$BASE/data/movie_catalog.sqlite" "$BASE/data/movie_catalog.$(date +%F).bak"
```

A `.bak` copied without its `-wal` companion can silently lose the tail of the last scan.

## Disaster Recovery / Rebuild

What is regenerable and what is not:

| Artefact | Regenerable? | How |
|---|---|---|
| `<base_dir>/assets/` (covers, thumbnails, frames) | **Yes** | Re-downloaded from TMDB/Fanart.tv and re-extracted per movie on the next scan that processes those titles. Git-ignored, so a fresh clone has none of it |
| `<base_dir>/state/scan_state.json` | **Yes — nothing to lose** | No code writes it today. `rescan.state_file` / `storage.state_file` only affect the resolved path; change detection reads the `scan_state` **table** in the database |
| `<base_dir>/logs/` | **Yes** | Nothing currently writes there; logs go to stderr |
| `<base_dir>/data/movie_catalog.sqlite` | **Yes, but expensive** | Derived from the media library plus provider APIs. Rebuilding means a full rescan of every endpoint (`scan`, not `rescan`), which for a large library is hours of ffprobe and API traffic. **Back this file up** |

Full rebuild from nothing:

```bash
./catalog reset-db    # empties every table in one transaction
./catalog scan        # re-walks every enabled endpoint and rebuilds everything
```

To reclaim disk space as part of a rebuild, delete the asset tree too — it is safe:

```bash
rm -rf /mnt/DATA7TB/llm_catalog/assets/*
```

Recovery decision guide:

- **Assets deleted or corrupt** → do nothing; the next `scan` re-downloads artwork for the movies it processes. Use `scan`, because `rescan` skips versions already marked `complete` and would leave the artwork missing.
- **Database lost, library intact** → `reset-db` (or just delete `movie_catalog.sqlite` plus its `-wal`/`-shm`) and run `scan`. Every endpoint is re-walked and re-enriched; expect to re-spend provider quota, since `provider_state` counters live in the database too.
- **Database recoverable from backup** → stop the scanner and API, restore `movie_catalog.sqlite` (and its `-wal` if you backed it up that way), then run `rescan` to pick up whatever was catalogued after the backup.
- **Media library changed** → not a recovery scenario; `rescan` handles new and changed files via fingerprints.

## Local CI

**CI runs only on this host.** No hosted CI service is configured or permitted by
operator policy: there is no CI configuration directory and no vendor pipeline
file in this repository. A hosted workflow did briefly exist and was **removed
deliberately by operator decision** — do not re-add one. The local runner in
`scripts/ci-local.sh` replaces it and is the single supported way to validate a
change.

The runner never needs a database, an SMB share, or `config.yaml`: both
`config.yaml` and `llm.yaml` are git-ignored because they hold real credentials,
so CI must work from a checkout that has only the `.example` templates. The
runner never reads or prints either file.

### What it enforces

| Stage | Enforces |
|---|---|
| `fmt` | `gofmt -l` over the repository's **tracked** `.go` files is empty. Unformatted files are printed and the stage fails |
| `build` | `go build ./...` succeeds |
| `vet` | `go vet ./...` succeeds |
| `test` | `go test ./... -count=1` passes, or `go test -race ./... -count=1` when `--race` is given |
| `python-provider` | Starts `examples/providers/python/provider.py` as a real subprocess on a real Unix socket and holds it to `pkg/plugin`'s conformance suite (`go test ./examples/providers/python/ -count=1 -v`). Missing `python3` **fails** the stage rather than skipping it: it is the only evidence that the socket protocol is language independent, and a skipped stage proves nothing |
| `shellcheck` | `shellcheck test_phase1.sh catalog-scan` passes. If `shellcheck` is not installed this is reported as **SKIP**, not as a pass |
| `phase1` | `./test_phase1.sh`, **only when `--phase1` is passed** |

### How to run it

```bash
make ci                 # the gate: fmt, build, vet, test, shellcheck
make ci-race            # same, with the test stage under the race detector
./scripts/ci-local.sh   # equivalent to `make ci`
```

Individual stages, useful while iterating:

```bash
make fmt      # gofmt check only      make lint   # gofmt + shellcheck
make build    # go build only         make test   # go test only
make fmt-fix  # rewrite files with gofmt
```

Useful flags on `scripts/ci-local.sh` directly:

```bash
./scripts/ci-local.sh --race       # go test -race ./... -count=1
./scripts/ci-local.sh --verbose    # echo each command and print the Go version
./scripts/ci-local.sh --only test  # run a single stage
                                   # (fmt|build|vet|test|python-provider|shellcheck|phase1)
./scripts/ci-local.sh --help       # usage
```

The script prints a section per stage and ends with a summary giving each stage's
result and elapsed time. It exits non-zero if any stage failed, so it is safe to
use directly in a pre-push hook.

### `--phase1` is off by default

`./test_phase1.sh` needs a **live SMB share with real credentials** and is slow: it
drives a real scan and deletes/restores the catalogue database. It is therefore
not part of the default gate.

When it does not run, the summary reports the stage as **SKIP** with the reason,
never as PASS — a skipped Phase 1 run is not evidence that the suite passes. Run
it deliberately when you have a reachable share:

```bash
make ci-phase1
# or: ./scripts/ci-local.sh --phase1
```

### Why the cache and temp directories are redirected

This host's root filesystem has been at 100% capacity, and a full root breaks the
whole machine rather than one build. Go's build cache and temp files default to
`$HOME/.cache/go-build` and `/tmp`, both on that root filesystem. Before any Go
command, the runner therefore exports:

```bash
export GOCACHE=/mnt/DATA7TB/llm_catalog/gocache
export TMPDIR=/mnt/DATA7TB/llm_catalog/tmp
export GOTMPDIR=/mnt/DATA7TB/llm_catalog/tmp
```

and creates those directories if missing. It refuses to run if either path would
resolve onto the root filesystem, so a typo cannot silently fill it. Every
`make` target delegates to the script, so no entry point can run Go with the
default root-filesystem cache. The three resolved paths are printed in the
runner's header on every run, with or without `--verbose`.

The only network the runner may need is Go module downloads; module cache location
is not changed.


## Known gaps

- No resume-after-interruption: an endpoint that fails mid-walk is retried from its root on the next run. Per-file work is not lost, though — an interrupted file stays `pending` and is retried.
- `provider_state.total_requests` and the three token counters are written by the LLM client only; metadata providers never increment them, so their `total_requests` stays `0`. `total_rate_limits` is never incremented by anything.
- `provider_events` only receives `state_transition`, `cooldown_start` and `admin_notified`; `cooldown_end`, `test_call`, `test_success` and `test_failure` are declared but never emitted, and nothing enters the `testing` state.
- Fanart.tv failures are swallowed by `enrichArtwork` and never recorded in `provider_state`, so that provider's health is invisible here.
- Watchmode and Trakt are wired in and issue valid requests (see [api-integration.md](api-integration.md)); Simkl is blocked on a real application key and is registered disabled in the provider registry. Expect Simkl in `auth_failed` for 24 h if it is enabled without one. Fanart.tv health is still invisible here.
- `scan_logs` is never written, so per-endpoint scan history does not exist in the DB.
- `logging.*` rotate settings and `scanner.skip_unchanged` are parsed but unused; the DB `scan_state` table is the only change-detection state. `storage.temp_dir` is resolved and exposed but nothing in the binary sets `TMPDIR` from it yet — export it yourself before long scans.
- Nothing installs a rotating file log handler, so `logging.output` (defaulted under `<base_dir>/logs/`) is advisory only.
- `reset-db` does not clean the assets tree, leaving orphaned covers and thumbnails on disk. The assets tree is regenerable, so deleting `<base_dir>/assets` is always safe.
- `database.wal_mode` is parsed but never read: `db.Open` always enables WAL. See [Backup & Restore](#backup--restore) for what that means when copying the file.
- `database.max_open_connections` / `max_idle_connections` are parsed but never read; `db.Open` hardcodes a 4-connection pool.
- `scanner.hash_algorithm` is parsed but never read: the content hash (only computed when `fast_scan: false`) is always SHA-256.
- Frame extraction samples only an opening window (≤120 s, 10 frames). It is a contact sheet, not coverage of the whole runtime.
- `GET /api/v1/covers/{movie_id}` and `/api/v1/artwork/{movie_id}/{type}` serve files from disk; they never fetch from a provider on demand, so a missing file stays missing until a scan regenerates it.
