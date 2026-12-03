# LLM Movie Catalog Utility

<p>
  <a href="LICENSE"><img alt="License: Apache 2.0" src="https://img.shields.io/badge/License-Apache%202.0-blue.svg"></a>
  <img alt="Go 1.26" src="https://img.shields.io/badge/Go-1.26-00ADD8.svg">
  <img alt="CI: local only" src="https://img.shields.io/badge/CI-local%20only-informational.svg">
</p>

<p align="center">
  <a href="logo/logo-transparent.png">
    <img src="logo/logo-readme.png" alt="LLM Movie Catalog" width="160" height="220">
  </a>
</p>

A Phase 1 movie cataloguing utility written entirely in Go, with a thin bash wrapper (`catalog-scan`). Recursively scans SMB movie libraries, analyses every video with ffprobe over a loopback HTTP server, detects movies, enriches metadata via TMDB and OMDB, generates locally rendered covers and thumbnails, and persists to SQLite. Fanart.tv, Watchmode and Trakt are integrated as additive merges and contributed data at the last live scan; Simkl is blocked on a credential, not on code (see [docs/providers/simkl.md](docs/providers/simkl.md)). LLM (DeepSeek first) is used only for ambiguous content via a strictly sequential, quality-ordered provider chain.

Providers are also expressed as registered objects behind a contract package (`pkg/provider`), inspectable and switchable over the HTTP API, and the whole API has a typed Go client (`pkg/sdk`). See [Provider Architecture and SDK](#provider-architecture-and-sdk).

## Architecture

```
llm_catalog/
├── catalog-scan          # Bash wrapper (thin, calls the Go binary)
├── config.yaml           # Runtime config (git-ignored, credentials)
├── config.yaml.example   # Committed example template
├── llm.yaml              # LLM provider chain (git-ignored)
├── llm.yaml.example      # Committed example template
├── go.mod                # Go module definition
├── go.sum                # Go module checksums (committed)
├── cmd/catalog/main.go   # Go binary entry point (CLI scanner)
├── cmd/api-gin/main.go   # Canonical REST API server (Gin Gonic, h2c HTTP/2)
├── cmd/api/main.go       # Legacy net/http API server (no /v1 prefix)
├── cmd/devsimkl/main.go  # Simkl fixture process (development only)
├── catalog               # Built CLI binary at repo root (git-ignored)
├── bin/catalog           # Optional build output location (git-ignored)
├── bin/api               # Optional build output location (git-ignored)
├── assets/               # In-repo placeholder only (contains just `assets/.gitkeep`); runtime artwork goes to <storage.base_dir>/assets
├── data/                 # Legacy in-repo DB location (git-ignored, absent from a fresh checkout); runtime DB is <storage.base_dir>/data
├── logs/                 # Legacy in-repo log dir (git-ignored); nothing writes here — logs go to stderr
├── scripts/
│   └── ci-local.sh       # The whole local CI pipeline (see "Verification and Local CI")
├── Makefile              # Thin wrappers around scripts/ci-local.sh
├── docs/                 # Full documentation
│   ├── README.md
│   ├── configuration.md
│   ├── architecture.md
│   ├── api-integration.md
│   ├── operations.md
│   ├── providers/
│   │   ├── architecture.md      # Provider contracts, registry, plugin protocol, SDK
│   │   ├── plugin-protocol.md   # Normative external provider protocol (v1)
│   │   └── simkl.md             # Simkl deferral and the local fixture procedure
│   └── superpowers/
│       ├── plans/
│       │   └── 2026-12-03-comprehensive-movie-catalog-fix.md
│       └── specs/
│           ├── 2026-01-XX-movie-catalog-design.md
│           ├── 2026-12-03-comprehensive-movie-catalog-fix-design.md
│           └── 2026-12-03-provider-cooldown-retry-system-design.md
├── examples/providers/python/  # Non-Go reference provider (stdlib only) + its conformance test
├── pkg/
│   ├── provider/         # Provider contracts + Registry (no vendors, no I/O)
│   ├── plugin/           # Out-of-process provider protocol v1: client, reference server, conformance suite
│   └── sdk/              # Typed Go client for the HTTP API (standard library only)
├── tools/simklfixture/   # Importable Simkl fixture handlers (development only)
├── internal/
│   ├── config/           # YAML config loading + validation
│   ├── db/               # SQLite schema + CRUD + migration (transactions)
│   ├── scanner/          # SMB walker, fingerprinting, enrichment, asset gen
│   ├── metadata/         # TMDB/OMDB/Fanart.tv/Watchmode/Trakt/Simkl enrichers
│   ├── llm/              # Sequential provider chain with fallback
│   ├── assets/           # Cover/thumbnail/frame generation via ffmpeg
│   ├── analyzer/         # Video file analysis via ffprobe
│   ├── parser/           # Filename parsing (titles, years, quality, source, codec)
│   ├── smb/              # go-smb2 SMB client
│   ├── providers/        # Built-in provider adapters wrapping internal/metadata + DefaultRegistry
│   └── api/v1/           # REST API handlers (Gin Gonic)
```

## Constraints & Design Decisions

| Constraint | Implementation |
|---|---|
| SMB roots | any number of `smb://<host>/<share>/<movies-directory>` endpoints, configured per deployment. Non-ASCII directory names are supported |
| Credentials | per-endpoint, supplied in configuration; a read-only account is sufficient and recommended |
| All Go + bash wrapper | `cmd/catalog/main.go` + `catalog-scan` |
| SQLite, create-if-missing | `internal/db/schema.go` `Open()` + `Migrate()` |
| Rescan only new/changed | Fingerprint stored in `scan_state`. With `fast_scan: true` (default) it is a SHA-256 of `path\|size\|mtime`; with `fast_scan: false` the file content is hashed over SMB |
| Multiple versions per title | `movie_versions` table, `movies.total_versions` counter |
| LLM only when deterministic fails | `parser.ParseFilename` confidence < `metadata_confidence_threshold` → ffprobe metadata cross-check → LLM |
| Strictly sequential LLM | `sync.Mutex` in `llm.Client` (plus `scanner.llmMu` around the pre-enrichment identify call); one in-flight request across all providers |
| Provider chain sorted by quality | `EnabledProviders()` sorts `quality_score` descending; disabled providers skipped |
| Every video analysed, no size cap | `analyzer.AnalyzeVideo` runs ffprobe over a loopback HTTP server with Range support (seeks header bytes only, never a full download) |
| Per-stream rows | `video_streams`: one row per video/audio/subtitle stream per version |
| Provider health + audit | `provider_state` (states, cooldown, backoff, cumulative counters) and `provider_events` (audit log) |
| TMDB primary, OMDB fallback | `internal/metadata` `Enricher.Enrich` stages 1–3 |
| Additive providers: Fanart.tv, Watchmode, Trakt, Simkl | Merged onto an accepted TMDB result: artwork, streaming availability, ratings. Trakt and Watchmode issue valid requests and contributed data at the last live scan; Simkl is registered disabled and needs a real app key |
| Provider registry | `pkg/provider.Registry`: capability-based selection (priority asc, then id asc), enable/disable and priority persisted in `provider_settings`, overrides loaded at startup |
| Provider API + SDK | `GET/PATCH /api/v1/providers[/{id}]`, and `pkg/sdk` (stdlib only) as a typed client for every endpoint |
| Assets under `assets/`, **never** git-versioned | `.gitignore` covers `assets/*` (keeps `assets/.gitkeep`); `internal/assets` regenerates them |
| Configs git-ignored + `.example` templates | `.gitignore` ignores `config.yaml`, `llm.yaml` |
| Concurrency | Bounded worker pool for file processing (`scanner.worker_count`, default 8) plus a listing semaphore (`endpoint.max_concurrent_listings`, default 8). `root_division_depth` only adds extra producer roots to that same pipeline |
| Transaction atomicity | Three short transactions per file: movie upsert; version insert; then streams + assets + subtitles + `scan_state` together |
| Cover = original size (4k/8k) | `cover_size: "original"` in config |
| Processing status tracking | `processing_status` column on `movie_versions`: created `pending`, flipped to `complete` in the same transaction that writes its streams/assets/subtitles, so a half-built version is retried rather than trusted |
| Enrichment status tracking | `enrichment_status` column on `movies`: `acceptMovie` decides acceptance, `validateMovie` only decides `complete` vs `partial` |
| Individual movie re-processing | `POST /api/v1/movies/{id}/reprocess` REST endpoint |
| Full REST API | Gin Gonic over cleartext HTTP/2 (h2c), 15 routes, described by a machine-readable contract |
| API contract | [`api/openapi.yaml`](api/openapi.yaml) — OpenAPI 3.1, checked against the router and live responses in CI |
| Frame extraction | ffmpeg reads the film through the same loopback Range server — no download, no size guard. It samples a bounded opening window (10 frames inside the first ≤120 s of runtime) |

## Development and test environment

Every figure produced during development was measured against a private test library read over
SMB. Those figures are **development test data only**: they describe that environment at that
time, not what you will see in your own deployment, and no library content, host name or count is
shipped with this repository.

For your own instance, ask the running service rather than trusting any number written here:

- `GET /api/v1/stats` for catalogue counters;
- `GET /api/v1/provider-states` for provider health;
- `GET /api/v1/providers` for what is registered, enabled, and why anything is unusable.

What the development environment demonstrated, stated without environment specifics:

- a full scan catalogued a library of several hundred films across two SMB endpoints with no
  unhandled errors, and a re-scan of an unchanged library did no redundant work;
- cover art was fetched for films that resolved to a provider record; films that did not were left
  without one rather than given a fabricated image;
- enrichment coverage was partial by design — a proportion of titles are genuinely absent from the
  metadata providers, and those are reported as `partial` rather than filled in;
- the deferred integrations behaved as documented: a provider without a valid credential reports
  itself unusable with a reason instead of silently contributing nothing.

### Known Issues

1. Any provider returning 401 needs a valid credential in `config.yaml` / `llm.yaml`.
2. Some filenames parse incorrectly (e.g., "Gate.2" parsed as part number, stripping "Gate 2").
3. Frame extraction also streams over the loopback Range server, so there is no 500 MB guard any more and no full-file download for ffmpeg.

Current provider health is not guessed from this section — query it:

```bash
curl -s http://localhost:8080/api/v1/provider-states | jq
```


## Quick Start

### 1. Configure

```bash
cp config.yaml.example config.yaml
cp llm.yaml.example llm.yaml
# Edit config.yaml with your SMB credentials, TMDB API key, OMDB keys, etc.
# Edit llm.yaml with your LLM provider API keys
```

### 2. Build and Run Scanner

```bash
# Build to bin/
go build -o bin/catalog ./cmd/catalog

# Or use the bash wrapper — it builds ./catalog at the repo root on first run
./catalog-scan scan

# Rescan only changed files
./catalog-scan rescan

# Check status
./catalog-scan status

# Reset database
./catalog-scan reset-db

# Show version
./catalog-scan version

# Print the resolved storage paths (database, assets, temp, logs, state)
./catalog-scan paths
```

Both binaries read `config.yaml` from the current working directory, so run them from the repository root.

### 3. Build and Run API Server

```bash
# Canonical API server (Gin Gonic, /api/v1/*)
go build -o bin/api ./cmd/api-gin
./bin/api
# Listens on :8080, or the CATALOG_API_ADDR env var

# Legacy net/http server (/api/*, on-demand cover resizing) — same default port,
# so only one of the two can run at a time
go build -o bin/api-legacy ./cmd/api
```

### 4. Verify

The database lives under `storage.base_dir` (default `/mnt/DATA7TB/llm_catalog`) and **not** in the repository. Ask the binary where it is instead of assuming:

```bash
# Resolve the catalogue DB path the running config actually uses
DB=$(./catalog-scan paths | sed -n 's/^CATALOG_DB_PATH=//p')

# Query the catalogue
sqlite3 "$DB" "SELECT * FROM movies LIMIT 10;"

# Check version count per movie
sqlite3 "$DB" "SELECT canonical_title, total_versions FROM movies ORDER BY total_versions DESC;"

# Check processing status
sqlite3 "$DB" "SELECT processing_status, COUNT(*) FROM movie_versions GROUP BY processing_status;"

# Check ffprobe analysis coverage
sqlite3 "$DB" "SELECT COUNT(*) FROM movie_versions WHERE analyzed_at IS NOT NULL AND analyzed_at != '';"

# Check per-stream rows
sqlite3 "$DB" "SELECT stream_type, COUNT(*) FROM video_streams GROUP BY stream_type;"

# Audit video streams by language and codec
sqlite3 "$DB" "SELECT language, codec_name, COUNT(*) FROM video_streams WHERE stream_type='audio' GROUP BY 1,2 ORDER BY 3 DESC;"
```

## Verification and Local CI

**CI runs only on this host.** No hosted CI service is configured or permitted by
operator policy: this repository has no CI configuration directory and no
vendor pipeline file. A hosted workflow did briefly exist and was **removed
deliberately** — do not re-add one. The local runner in `scripts/ci-local.sh`
replaces it and is the only supported way to validate a change.

Run the full gate before you push or hand off:

```bash
make ci                 # gofmt, build, vet, test, python-provider, shellcheck
make ci-race            # same gate, tests under the race detector
./scripts/ci-local.sh   # equivalent to `make ci`
```

Individual stages while iterating:

```bash
make fmt      # gofmt -l over tracked .go files (fails if anything is unformatted)
make build    # go build ./...
make test     # go test ./... -count=1
make lint     # gofmt check + shellcheck on test_phase1.sh and catalog-scan
make fmt-fix  # rewrite tracked .go files with gofmt
```

The runner prints one section per stage and ends with a summary showing each
stage's result and elapsed time, exiting non-zero if any stage failed. Flags:
`--race` (test under the race detector), `--verbose` (echo each command and print
the Go version), `--only NAME` (run named stage(s) instead of all of them: `fmt`,
`build`, `vet`, `test`, `python-provider`, `shellcheck`, `phase1`, which is what every
`make` target uses), `--help`.

`--phase1` is **off by default**: `./test_phase1.sh` drives a real scan against a
live SMB share with real credentials and deletes/restores the catalogue database.
When it does not run, the summary reports it as **SKIP** with the reason — never as
PASS. Run it deliberately with `make ci-phase1` when you have a reachable share.

If `shellcheck` is not installed, that stage reports **SKIP** and the rest of the
gate still runs. The `python-provider` stage is the opposite: a host without
`python3` **fails** it, because that stage is the only evidence that the provider
protocol is language independent.

The runner never reads or prints `config.yaml` or `llm.yaml`; both are git-ignored
and hold real credentials.

**Disk safety:** this host's root filesystem has been at 100% capacity, and a full
root breaks the whole machine. Before any Go command the runner exports
`GOCACHE=/mnt/DATA7TB/llm_catalog/gocache` plus `TMPDIR` and `GOTMPDIR` on the same
data volume, creating them if missing, and refuses to run if those paths would
resolve onto the root filesystem. Every `make` target delegates to the script, so
no entry point can run Go with the default root-filesystem cache. See
[docs/operations.md](docs/operations.md#local-ci).

## CLI Reference

`cmd/catalog` is the CLI. `./catalog-scan` is a hand-written bash wrapper around it: it builds `./catalog` at the repository root when that binary is missing (or when you pass `--rebuild`), then `exec`s the command with the remaining arguments forwarded verbatim, so the binary's exit code and signals such as `^C` reach it unchanged. `./catalog-scan <command> --help` prints the wrapper's own help instead of forwarding the flag (the Go binary has no flag parser). All commands read `config.yaml` from the working directory, so run them from the repo root.

| Command | Wrapper | What it does |
| --- | --- | --- |
| `scan` | `./catalog-scan scan` | Walks every enabled endpoint and processes every video file it finds. It opens/creates and migrates the database and the provider-state tables itself; it does **not** skip already-complete files |
| `rescan` | `./catalog-scan rescan` | Same walk, but skips a file whose fingerprint matches `scan_state` **and** whose version is `processing_status = 'complete'`. Also skips fingerprints already catalogued complete elsewhere |
| `reset-db` | `./catalog-scan reset-db` | Deletes all rows from all ten tables in one transaction (child tables first). Files under `assets/` are left on disk |
| `status` | `./catalog-scan status` | Prints movie count, version count, configured endpoint count and one line per endpoint. No DB writes |
| `paths` | `./catalog-scan paths` | Prints the **resolved** storage locations as shell-friendly `KEY=value` lines: `CATALOG_DB_PATH`, `CATALOG_ASSETS_ROOT`, `CATALOG_TEMP_DIR`, `CATALOG_LOGS_DIR`, `CATALOG_STATE_FILE`, `CATALOG_STORAGE_BASE`. Non-fatal storage warnings go to stderr |
| `providers` | none — run `catalog providers …` | `list`, `enable`, `disable`, `priority` or `probe` one provider. The wrapper rejects commands it does not know, so call the binary directly |
| `plugin` | none — run `catalog plugin …` | `verify --socket <path>` runs the conformance suite against a live provider; `scaffold <dir> --language go\|python` writes a runnable skeleton. Reads neither `config.yaml` nor the database |
| `version` | `./catalog-scan version` | Prints `llm-catalog v0.1.0 (Phase 1)` |
| — | `./catalog-scan help` | Wrapper-only usage text |
| — | `./catalog-scan --rebuild [cmd]` | Rebuilds `./catalog` first, then runs `cmd`. Needed after any Go change: the wrapper only builds when the binary is missing |

Running `catalog` with no argument (or an unknown command) prints usage and exits non-zero. There is no `serve`/`api` subcommand: the API is a separate binary.

`catalog paths` is the supported way for scripts to locate the storage it actually uses — nothing needs to assume `./data/`. `test_phase1.sh` calls it and reads `CATALOG_DB_PATH`, `CATALOG_ASSETS_ROOT`, `CATALOG_TEMP_DIR` and `CATALOG_LOGS_DIR` out of the output, so the suite operates on the real database rather than a guessed path. See [docs/operations.md](docs/operations.md#resolving-storage-paths-catalog-paths).

## Video Analysis

Every video file that is processed is analysed — there is no size limit on analysis.

1. The scanner calls `analyzer.AnalyzeVideo`, which starts an in-process loopback HTTP server (`127.0.0.1`, ephemeral port) serving the SMB file handle through `http.ServeContent`, so it honours `Range` requests. The same helper (`analyzer.ServeMedia`) is reused for frame extraction, so ffmpeg also reads only the byte ranges it needs.
2. `ffprobe -show_format -show_streams -show_chapters` reads only the header bytes it needs (typically a few MB) instead of downloading the movie. The probe is bounded by a 5-minute context.
3. The quality label is classified by **width with tolerance** — 1080p is `width >= 1800` **or** `height >= 1000` — because a height-based test mislabels every letterboxed film: a 2.39:1 1080p release is 1920x800..816, so demanding `height >= 1080` reported 720p for most of a real library. The same tolerance applies to 4K (`>=3400w` or `>=1900h`), 1440p (`>=2500w` or `>=1400h`) and 720p (`>=1200w` or `>=680h`).
4. The result lands on the `movie_versions` row: `quality_label`, `quality_score`, `container_format`, `overall_bitrate`, `duration_seconds`, `video_hdr`, `video_codec`, `video_profile`, `video_bitrate`, `video_framerate`, `video_resolution`, `video_colorspace`, `video_chroma`, `audio_tracks` (JSON), `subtitle_tracks` (JSON), `analysis_version`, `analyzed_at`.
5. One `video_streams` row per video/audio/subtitle stream is written in the same transaction, so per-track queries work without parsing JSON.

If ffprobe fails, the failure is logged as a warning and the movie is still catalogued — the version row simply has no analysis fields.

There is no size limit, for analysis or for frames. Both paths go through the loopback Range server, so nothing is downloaded or buffered in full. Frame extraction does not read the whole runtime, though: the sampler is clamped to an opening window of at most 120 s (10 frames), so a two-hour film costs the same as a ten-minute one. Frames are skipped only when `assets.generate_video_thumbnails` is false or `ffmpeg` is not on `PATH`.

## API Endpoints (Phase 2 — Gin Gonic over h2c HTTP/2)

| Method | Endpoint | Description |
| --- | --- | --- |
| GET | `/health` | Health check |
| GET | `/api/v1/movies` | List movies (paginated) |
| GET | `/api/v1/movies/{id}` | Get full movie detail with versions |
| GET | `/api/v1/movies/{id}/versions` | Get all versions for a movie |
| GET | `/api/v1/versions/{id}` | Get a single version |
| GET | `/api/v1/versions/{id}/streams` | Get video/audio/subtitle streams |
| GET | `/api/v1/search?q=QUERY` | Search movies by title or plot |
| GET | `/api/v1/stats` | Catalogue statistics |
| GET | `/api/v1/provider-states` | Provider state/cooldown/token totals |
| GET | `/api/v1/covers/{movie_id}` | Get cover image (original size) |
| GET | `/api/v1/artwork/{movie_id}/{type}` | Get artwork (logo, clearart, discart) |
| POST | `/api/v1/movies/{id}/reprocess` | Re-process individual movie from clean slate |
| GET | `/api/v1/providers` | Every registered provider, enabled or not, ordered by priority then id |
| GET | `/api/v1/providers/{id}` | One provider; unknown id is a 404 |
| PATCH | `/api/v1/providers/{id}` | Set `enabled` and/or `priority`; persisted before the in-memory change |

## Provider Architecture and SDK

A caller asks for a *capability*, never for a vendor. Three layers, in dependency order:

| Layer | Package | Holds |
| --- | --- | --- |
| Contracts | `pkg/provider` | `Identity`, `Kind`, `Capability`, `Health`, `Query`, `Ref`, `Candidate`, `Record`, `Artwork`, the five capability interfaces, `Registry` |
| Built-ins | `internal/providers` | Adapters over the existing `internal/metadata` clients, plus `DefaultRegistry(cfg, healthFn, …)` |
| External | `pkg/plugin` | Protocol v1 (newline-delimited JSON over a Unix socket), client adapter, reference server, reusable conformance suite |

`Registry.Register` refuses an empty id, a duplicate id, an unknown capability, and a capability the provider declares but does not implement. `Registry.ByCapability` returns only **enabled** providers, ordered by `priority` ascending then `id` ascending, so the same configuration always produces the same call sequence. Priority defaults are constants in `internal/providers/register.go` (`tmdb` 10, `omdb` 20, `trakt` 30, `watchmode` 40, `simkl` 50, `fanart` 60, `llm` 100); an operator override is persisted in the `provider_settings` table, whose nullable `enabled`/`priority` columns mean "no override here".

`pkg/sdk` is a typed client for the whole HTTP API. Its implementation imports nothing but the standard library (no web framework, no `internal/` packages; `pkg/provider` is permitted by its import-scope test but unused today):

```go
client, err := sdk.New("http://127.0.0.1:8080")
if err != nil {
	return err
}

providers, err := client.Providers().List(ctx)
for _, p := range providers.Providers {
	fmt.Printf("%s enabled=%t priority=%d health=%s\n", p.ID, p.Enabled, p.Priority, p.Health.State)
}

movie, err := client.Movies().Get(ctx, 123)
if sdk.IsNotFound(err) {
	return nil // no such movie
}
```

Status, stated precisely: the contracts, the registry, the seven built-in adapters, the plugin protocol and the SDK are implemented and covered by tests (`pkg/provider`, `internal/providers`, `internal/providerruntime`, `pkg/plugin`, `pkg/sdk`, `internal/api/v1`, `internal/db`). Both binaries wire it: `cmd/api-gin` registers the seven built-ins before serving the provider endpoints, and `cmd/catalog` installs `enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))` so `PATCH /api/v1/providers/{id}` or `catalog providers disable <id>` changes what the next enriched movie does, with no restart. A provider the build cannot reach is registered **disabled with a reason** rather than omitted, so `GET /api/v1/providers` tells the truth about what is missing.

### External providers at runtime

A provider written in any language is loaded at startup from an optional `external_providers` list, so it joins that same registry instead of a parallel code path:

```yaml
external_providers:            # optional; absent means no external providers
  - id: python-reference       # must equal the id the provider declares in its manifest
    socket: /run/user/1000/llm-catalog-python.sock
    priority: 70               # unset means 70: after the built-ins (10..60), before `llm` (100)
    enabled: true              # absent means enabled; a PATCH through the API overrides it
```

Each socket is dialled at startup, its `describe` manifest fetched and validated, and the provider registered with `source: "external"`. A provider that cannot be loaded does not block startup and does not affect the built-ins: it is registered anyway and reports `health.state: unavailable` with a reason naming the socket and the failure. A duplicate id — including one that collides with a built-in — fails startup and names both sides.

Two commands serve plugin authors. Neither reads `config.yaml` or the database:

```bash
catalog plugin scaffold ./my-provider --language go   # or --language python
catalog plugin verify --socket /run/user/1000/llm-catalog-python.sock
```

`verify` runs ten named conformance checks over the socket and exits non-zero on any failure. Its fixture flags default to the scaffolded sample catalogue, so a provider serving different records passes `--query`, `--known-tmdb`, `--missing-tmdb` and `--missing-query`; [`examples/providers/python`](examples/providers/python/README.md) is a worked example. The protocol itself is specified normatively in [`docs/providers/plugin-protocol.md`](docs/providers/plugin-protocol.md).

What is not yet true: the scan's enrichment path still runs the hard-coded stages in `internal/metadata` and never consults `Registry.ByCapability`, so a registered external provider is loaded, listed, ordered and probeable (`catalog providers probe <id>`) but is not called during a scan, and its results are not gated by `acceptMovie`. Tracked in [MASTER_TODO.md](MASTER_TODO.md).

## Multi-Provider Metadata Chain

`Enricher.Enrich` (`internal/metadata/enricher.go`) has three real stages. Only the first two are fallbacks; the rest are additive merges performed *after* an accepted TMDB result.

1. **TMDB** (stage 1) — canonical title, poster, backdrop, cast, crew, genres, runtime. Result must pass `acceptMovie`.
   - On success, the following are merged onto the same record: **Watchmode** (streaming providers, release date, runtime, rating), **Trakt.tv** (rating, longer plot, genres, cast), **Simkl** (rating, plot, genres, cast), **Fanart.tv** (logo, clearart, discart). Each merge is skipped while its provider is in cooldown or `auth_failed`. Watchmode (two calls: `/v1/search/` then `/v1/title/{id}/details/`) and Trakt (`/search/tmdb/{id}?type=movie`, since a TMDB id is not a Trakt id) issued valid requests at the last live scan and contributed data; Simkl still needs a real application key (see [docs/providers/simkl.md](docs/providers/simkl.md)).
2. **OMDB** (stage 2) — fallback when TMDB is unavailable, has no match, or its result fails acceptance. Looks up by IMDb ID first, then title + year.
3. **LLM** (stage 3) — fallback when stages 1–2 both fail **and** the filename parse confidence is below `scanner.metadata_confidence_threshold`. The title the LLM names is resolved through TMDB, so stage 3 can only succeed when TMDB has that record.

The LLM is also reachable from the scanner *before* this chain: when the filename parse confidence is below the threshold, the scanner runs the ffprobe tag cross-check, and if that also falls short it asks the LLM for a title first and then calls `Enrich` with the LLM's answer. For a well-parsed filename no LLM call is made at all.

### Acceptance vs completeness

There are two gates, and they are deliberately different:

- **`acceptMovie` decides whether the result is written at all.** A real title (>= 2 chars), a plausible year (1888 – current+2), a plot (>= 10 chars) and at least one external identifier (a TMDB id **or** an IMDb `tt` id) is enough. This is what makes the OMDB fallback rung reachable: no non-TMDB provider can supply a TMDB id, an original-size TMDB poster, cast, genres *and* runtime, so a stricter acceptance gate silently discarded every fallback result.
- **`validateMovie` decides `complete` vs `partial`.** It demands the full TMDB field set (TMDB id, IMDb id, plot, 2-letter language, cast/actors, `image.tmdb.org/t/p/original` poster, genres, runtime). Failing it no longer rejects the row — it labels the row `partial`.

### "No match" is not a provider failure

An empty answer and a broken provider are different events. `errNotFound` marks the healthy empty answer (TMDB returned zero or undisambiguable results, OMDB replied `Movie not found!` / `Incorrect IMDb ID.`). All three stages record **success** for a not-found and only record a **failure** for a genuine fault, so an obscure title cannot burn a provider's `consecutive_failures` and cool it down for the rest of the scan. OMDB `Response="False"` payloads are classified: `Movie not found!` and `Incorrect IMDb ID.` are not-found, while `Invalid API key!` and `Request limit reached!` stay real failures.

Provider health is attributed to the provider that actually faulted. Stage 3 resolves the LLM's title through TMDB, so the resulting TMDB miss is recorded as an LLM success, not an LLM failure — the LLM answered; TMDB has no record of that title.

### API Keys

Only **OMDB** accepts multiple keys (`api_keys`) and rotates them on 401/403/rate-limit. Every other provider takes a single credential:
```yaml
omdb:
  api_keys: ["YOUR_OMDB_KEY_1", "YOUR_OMDB_KEY_2"]
watchmode:
  api_key: "YOUR_WATCHMODE_API_KEY"   # single key only
```

## LLM Provider Chain

- **DeepSeek first.** The shipped `llm.yaml.example` puts DeepSeek (`https://api.deepseek.com/v1`, `deepseek-chat`) at `quality_score: 100`. DeepSeek is OpenAI-compatible, so it is normally declared with `type: "openai"`; a dedicated `type: "deepseek"` client also exists.
- **Ordering:** `EnabledProviders()` filters `enabled: true` and sorts by `quality_score` descending.
- **Sequential:** `llm.Client` holds a `sync.Mutex` for the whole `IdentifyMovie` call — exactly one request is in flight at a time.
- **Cooldown / backoff:** transient failures transition `provider_state` to `cooling_down` with exponential backoff (`base << (consecutive_failures-1)`, capped at `MaxCooldownSeconds` = 300 s). A cooling-down or auth-failed provider is skipped, not retried.
- **Terminal faults:** `400`, `401`, `403`, `404`, `412` and `422` are treated as configuration/contract faults — they cannot heal mid-scan — so they set `auth_failed` with a 24 h cooldown instead of an exponential backoff that would retry a broken endpoint. A `401`/`403` is a credential fault, a `400`/`404`/`412`/`422` a request-contract fault; both park the provider for 24 h and auto-reset afterwards.
- **Not-found** answers are recorded as successes, never as failures — see [Acceptance vs completeness](#acceptance-vs-completeness).
- **Quality gate:** if a provider returns confidence below `fallback_below_quality_score/100`, the next provider is tried.
- **Token accounting:** `provider_state` keeps `total_requests`, `total_tokens`, `total_prompt_tokens`, `total_completion_tokens`, `total_failures`, `total_auth_failures`, `total_rate_limits` per provider.
- **Audit:** `provider_events` records `state_transition`, `cooldown_start`, `cooldown_end`, `test_call`, `test_success`, `test_failure`, `admin_notified` with old/new state, error code, cooldown seconds and retry count.

### Cover Resolution

All covers downloaded at TMDB `original` size (typically 2000x3000+ pixels) suitable for 4k/8k backgrounds.

**Naming:**
- `cover_{movie_id}.jpg` — Poster at original resolution
- `backdrop_{movie_id}.jpg` — Backdrop at original resolution
- `logo_{movie_id}.png` — HD logo (transparent)
- `clearart_{movie_id}.png` — Character art (transparent)
- `discart_{movie_id}.png` — Disc art

## Documentation

| Doc | Description |
| --- | --- |
| [docs/README.md](docs/README.md) | Documentation index and asset/secret policy |
| [docs/configuration.md](docs/configuration.md) | Full configuration reference |
| [docs/architecture.md](docs/architecture.md) | System architecture, concurrency, DB schema |
| [docs/api-integration.md](docs/api-integration.md) | All API providers, endpoints, rate limits |
| [docs/operations.md](docs/operations.md) | Operational procedures, scanning, recovery, local CI |
| [docs/providers/architecture.md](docs/providers/architecture.md) | Provider contracts, registry selection rules, plugin protocol, SDK |
| [docs/providers/plugin-protocol.md](docs/providers/plugin-protocol.md) | Normative external provider protocol v1: transport, framing, every method, every error |
| [examples/providers/python/README.md](examples/providers/python/README.md) | The non-Go reference provider: run it, verify it, register it |
| [docs/providers/simkl.md](docs/providers/simkl.md) | why Simkl is deferred, and how to run it locally against the fixture |
| [docs/superpowers/specs/2026-01-XX-movie-catalog-design.md](docs/superpowers/specs/2026-01-XX-movie-catalog-design.md) | Original design spec |
| [docs/superpowers/specs/2026-12-03-comprehensive-movie-catalog-fix-design.md](docs/superpowers/specs/2026-12-03-comprehensive-movie-catalog-fix-design.md) | Comprehensive fix design |
| [docs/superpowers/plans/2026-12-03-comprehensive-movie-catalog-fix.md](docs/superpowers/plans/2026-12-03-comprehensive-movie-catalog-fix.md) | Implementation plan |

## Validation Rules

Two gates, in this order (both in `internal/metadata/enricher.go`).

**`acceptMovie` — may this result be catalogued?** Failing it discards the result and moves down the fallback chain:

| Field | Requirement |
| --- | --- |
| canonical_title | Length >= 2 |
| year | 1888 – current_year+2 |
| external identifier | A TMDB id > 0 **or** an IMDb id starting `tt` with length >= 7 |
| plot | Length >= 10 |

**`validateMovie` — is it `complete` or only `partial`?** Failing it does *not* reject the row; `finaliseAcceptance` labels it `partial`. Every check must pass for `complete`:

| Field | Requirement |
| --- | --- |
| canonical_title | Length >= 2 |
| year | 1888 – current_year+2 |
| tmdb_id | >0 |
| imdb_id | Starts with `tt` and length >= 7 |
| plot | Length >= 10 |
| language | Exactly 2 characters |
| actors or cast | At least one non-empty |
| genres | At least one entry |
| cast | At least one entry |
| runtime | >0 |
| poster_path | Must contain `image.tmdb.org/t/p/original` |

`enrichment_status` therefore has three reachable values: `pending` (the default, not yet enriched), `partial` (accepted, but short of the strict field set) and `complete` (the strict set passed). Score ranges and local file existence are **not** validated. There is no version-level validation gate: a `movie_versions` row is written from whatever ffprobe reported, and analysis failure is logged as a warning rather than aborting the movie.

## Known gaps

These are behaviours the code does not implement today, listed so the docs do not overpromise:

- **A registered external provider is not yet called during a scan.** It is loaded from
  `external_providers`, listed with `source: "external"` and probeable with
  `catalog providers probe <id>`, but `internal/metadata`'s enrichment stages do not consume
  `pkg/provider` providers, so an external provider's results are neither merged nor gated by
  `acceptMovie`.
- **`pkg/sdk` is not yet exercised against a live service in CI.** It has 42 wire-level cases in `sdk_test.go` against `httptest` servers emitting the handlers' JSON, plus 3 import-scope cases in `doc_test.go`, and `cmd/smoketest`, which runs every SDK call against a running instance and reports PASS/FAIL per call. That runner exists but is not part of `make ci` (it needs a live server and a populated catalogue).
- **Simkl needs a real application key** (operator action); its live API answers `{"error":"client_id_failed"}` for the configured id. Fanart.tv never records provider health at all, so a failing Fanart call is invisible in `provider_state`.
- `provider_events` only ever receives `state_transition`, `cooldown_start` and `admin_notified`. `cooldown_end`, `test_call`, `test_success` and `test_failure` are declared but never written: the test-call helpers (`CanAttemptTestCall`, `UpdateProviderStateAfterTestCall`) have no callers, so the `testing` state is also never entered.
- `provider_state.total_requests`, `total_tokens`, `total_prompt_tokens` and `total_completion_tokens` are written by the LLM client only (`recordTokenUsage`). The metadata clients never touch them, so a metadata provider's `total_requests` stays `0` no matter how many lookups it served. `total_rate_limits` is never incremented by anything.
- `tmdb.enable_omdb_fallback` is parsed but never read: stage 2 runs whenever OMDB has a configured key, regardless of the flag.
- A *genuine* TMDB transport error raised inside stage 3 (`enrichWithLLM` → `enrichWithTMDB`) is still attributed to the `llm` provider. Only a TMDB **miss** is correctly attributed as an LLM success.
- `scan_logs` is never written. `db.LogScanEvent` exists but has no callers, so there is no per-endpoint scan history in the DB.
- `logging.*` in `config.yaml` is unused: both binaries log through the default `slog` handler to stderr, with no file output or rotation. `logging.level` and `logging.format` are not applied either; only `logging.output` affects the *resolved* path.
- `rescan.full_rescan_hours`, `rescan.detect_changes`, `rescan.state_file` and `scanner.skip_unchanged` are parsed but not enforced; the `scan_state` table is the only change-detection state.
- The `opencv` config section is parsed but unused. The pre-LLM cross-check (`opencvCrossCheck`) reads ffprobe `format_tags`; it does not load OpenCV or sample frames.
- `config.llm.timeout_seconds` and `config.llm.max_retries` are ignored by the LLM client, which uses `llm.yaml` `execution.*` instead.
- Only `smb://` roots scan. `type: ftp | nfs | https | webdav` is accepted by the config parser and then rejected by the scanner; the `type` value itself is informational and only the `root` prefix is checked.
- `scanner.hash_algorithm` is parsed but never read: the content hash (used only when `fast_scan: false`) is always SHA-256.
- `endpoint.port` is parsed but never read: the port comes from the `smb://host:port/share` root URL and defaults to 445.
- `database.max_open_connections` / `max_idle_connections` and `assets.thumbnail_format` are parsed but never read: `db.Open` hardcodes a 4-connection pool and thumbnails are always JPEG.
- No Phase 2 client exists in this repository: the only consumer of the catalogue today is the REST API plus `sqlite3` by hand.
- `GET /api/v1/stats` reports `api_keys_configured` as a hardcoded `4`, not a real count.
- There is no resume-after-interruption; a failed endpoint restarts its walk on the next run.
- Cover download validates JPEG magic bytes and a 1 KB floor only — no pixel-dimension check and no perceptual-hash dedup.

## License

Licensed under the **Apache License, Version 2.0**. The full text is in [LICENSE](LICENSE).

Copyright 2026 Милош Васић.

Unless required by applicable law or agreed to in writing, software distributed under the
License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either
express or implied. See the License for the specific language governing permissions and
limitations under the License.

Two notes so the licensing position is unambiguous:

- `submodules/constitution` is a separate, pinned repository with its own licence; the Apache
  terms above cover the code in this repository, not the submodule's contents.
- Per-file SPDX headers are deliberately not stamped across the tree. The Apache text applies by
  virtue of this LICENSE file and this section, and sprinkling headers on sixty files would add
  noise without adding permission that is not already granted.