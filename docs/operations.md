# Operations

## Commands (via bash wrapper)

`catalog-scan` is a hand-written bash wrapper (versioned — it is source, not a build artifact). On first run it builds the CLI binary to `./catalog` at the repository root, then forwards the command and any extra arguments to it.

```bash
# Initial full scan of all configured endpoints
./catalog-scan scan

# Efficient rescan — only new/changed titles
./catalog-scan rescan

# Delete database and start over
./catalog-scan reset-db

# Show catalogue summary
./catalog-scan status

# Show version
./catalog-scan version

# Wrapper help
./catalog-scan help
```

The same commands work directly: `./catalog scan`, or via `go run ./cmd/catalog scan`. Each command loads `config.yaml` from the current working directory, so run it from the repository root.

`status` prints movie count, version count, the number of configured endpoints and one line per endpoint (`id`, `type`, `root`). It prints all configured endpoints, including disabled ones.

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
6. Only new, changed, or incompletely-processed files go through analysis, metadata enrichment and asset generation.

Only `./catalog-scan rescan` performs change detection. `./catalog-scan scan` re-processes every file it finds.

## What Happens Per File

For every video file that is not skipped, in order:

1. **ffprobe analysis** over a loopback HTTP range server — container, duration, bitrate, all streams, HDR detection, quality label/score. A probe failure is logged as a warning and the file is still catalogued without analysis fields.
2. **Filename parsing** with a confidence score.
3. **Identification** — if confidence is at or above `scanner.metadata_confidence_threshold`, enrichment proceeds with the parsed title. Otherwise the ffprobe `format_tags` cross-check runs first, and only if that also falls short is the LLM asked. Enrichment itself is TMDB, then OMDB on failure.
4. **Assets** — cover download, thumbnails, and (if `generate_video_thumbnails`) frames. Frames are read by ffmpeg through the loopback range server, so there is no size cap and no local copy of the video.
5. **Single transaction** — movie upsert, version row with analysis fields, `video_streams` rows, `assets` rows, subtitle rows and matches, and the `scan_state` fingerprint.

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

Every provider call is gated on `provider_state`. When a provider starts failing:

- It transitions to `cooling_down` with `cooldown_until = now + base << (consecutive_failures-1)` seconds, capped at 300 s.
- Base cooldown is 1 s for metadata providers and `deepseek`, 5 s for `llm`.
- It is skipped entirely while cooling down — no HTTP call, no retry storm.
- An auth error sets `auth_failed`, which is excluded for 24 hours and then auto-resets.
- Every transition is appended to `provider_events` for audit.

Inspect live state:

```bash
curl -s http://localhost:8080/api/v1/provider-states | jq
```

```sql
-- Who is currently blocked, and until when?
SELECT provider_name, state, cooldown_until, consecutive_failures
FROM provider_state WHERE state != 'healthy';

-- Cumulative token spend per provider
SELECT provider_name, total_requests, total_tokens, total_failures, total_auth_failures
FROM provider_state ORDER BY total_tokens DESC;

-- Recent state changes
SELECT created_at, provider_name, event_type, old_state, new_state, error_message
FROM provider_events ORDER BY id DESC LIMIT 50;
```

## Error Handling & Recovery

- **SMB dial/mount failure:** retried `endpoint.retry_count` times (default 3) with a fixed `endpoint.retry_delay_seconds` sleep (default 5 s) per attempt, then the endpoint's scan aborts with an error. There is no reconnect-and-resume: a mid-scan connection loss fails that endpoint, and the next `rescan` starts from the top with change detection skipping everything already catalogued.
- **API rate limits:** per-provider token bucket from `rate_limit_per_second`, plus cooldown/backoff in `provider_state`.
- **Corrupted or unreadable video:** ffprobe error logged as a warning, movie catalogued without analysis fields.
- **LLM provider failure:** recorded in `provider_state`, then the next enabled provider by `quality_score` is tried.
- **Database write errors:** the per-file transaction is rolled back and the error is returned; the scan stops with `scan failed: ...`.
- **Missing cover / frame generation failures:** logged as warnings, the version is still written.

## Logging

`cmd/catalog` and both API servers use the standard `slog` default logger, which writes human-readable text to **stderr**. Nothing currently installs a file handler, so:

- `logging.output` (`./logs/catalog.log` in the template) is not written by the binary.
- `logging.rotate_max_size_mb` and `logging.rotate_max_backups` are not applied.
- To keep a log, redirect stderr yourself, e.g. `./catalog-scan scan 2>&1 | tee -a logs/catalog.log`.

Scan errors are **not** written to the `scan_logs` table: `db.LogScanEvent` exists but has no callers today.

## Disk Layout & Git Versioning

- **Committed:** source code, `catalog-scan` wrapper, docs, `config.yaml.example`, `llm.yaml.example`, `assets/.gitkeep`.
- **Git-ignored:** `config.yaml`, `llm.yaml`, `data/` (SQLite + WAL/SHM), `assets/*` (everything except `.gitkeep`), `logs/`, `*.log`, `bin/`, the built `./catalog`, `./api` and `./api-gin` binaries, and `fcm` (a locally specific helper script that may embed keys).

Assets are generated locally and are regenerated from provider metadata plus source media. Downloading or committing obtained media is forbidden: the repository must stay free of obtained content and of anything specific to one operator's library. Only `assets/.gitkeep` is versioned, so the directory survives a clone.

## Backup & Restore

The catalogue is a single SQLite file plus the `assets/` tree:

```bash
# Consistent copy while the scanner is not running
cp data/movie_catalog.sqlite data/movie_catalog.$(date +%F).bak
tar -czf assets-$(date +%F).tar.gz assets/

# Restore
cp data/movie_catalog.2026-01-01.bak data/movie_catalog.sqlite
```

Losing `assets/` is recoverable — the cover and thumbnail files reappear on the next run that processes those movies. Losing `data/movie_catalog.sqlite` means a full rescan.

## Known gaps

- No resume-after-interruption: an endpoint that fails mid-walk is retried from its root on the next run.
- `scan_logs` is never written, so per-endpoint scan history does not exist in the DB.
- `logging.*`, `rescan.*` and `scanner.skip_unchanged` are parsed but unused; the DB `scan_state` table is the only change-detection state.
- `reset-db` does not clean `assets/`, leaving orphaned covers and thumbnails on disk.
