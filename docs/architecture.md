# Architecture

## Overview

The Movie Catalog Utility is a single Go binary (`catalog`) driven by a bash wrapper (`catalog-scan`). It scans SMB network shares recursively, analyses every video with ffprobe, detects movies, enriches metadata via TMDB/OMDB plus a set of merge providers, generates thumbnails, and persists to SQLite.

## Modules

| Module | Responsibility |
| --- | --- |
| `cmd/catalog` | CLI entry point, command dispatch (`scan`, `rescan`, `reset-db`, `status`, `paths`, `version`) |
| `cmd/api-gin` | Canonical REST API server (Gin Gonic over h2c HTTP/2), `/api/v1/*` |
| `cmd/api` | Legacy `net/http` server, `/api/*` without the `v1` prefix, on-demand cover resizing |
| `internal/config` | Loads `config.yaml`, validates, exposes config structs |
| `internal/db` | SQLite schema, migrations, queries, transactions, provider state manager |
| `internal/scanner` | Recursive SMB walker, change detection, worker pool, root division, per-file pipeline |
| `internal/analyzer` | ffprobe video analysis over a loopback HTTP range server; quality scoring, HDR detection |
| `internal/metadata` | TMDB/OMDB/Fanart.tv/Watchmode/Trakt/Simkl clients, enrichment chain |
| `internal/providers` | Provider adapters over those clients (search/details/availability/artwork/chat) plus `DefaultRegistry` |
| `internal/providerruntime` | Wiring layer: `RegisterDefaults`, `RegisterExternal`, `EnabledFunc`, `DatabaseChatExecutor` — builds a populated registry for a process, built-ins then configured externals |
| `pkg/provider` | Provider contracts, capability interfaces and `Registry` (no vendors, no I/O) |
| `pkg/plugin` | Out-of-process provider protocol v1, client adapter, reference server, reusable conformance suite |
| `pkg/sdk` | Typed Go client for the whole HTTP API (standard library plus `pkg/provider`) |
| `tools/simklfixture`, `cmd/devsimkl` | Simkl fixture handlers and process, development only |
| `internal/llm` | Provider chain, sequential execution, cooldown/backoff, token accounting |
| `internal/assets` | Cover download + validation, thumbnails, ffmpeg frame extraction |
| `internal/parser` | Filename parsing (title, year, quality, source, codec) and confidence scoring |
| `internal/smb` | go-smb2 SMB client helpers |
| `internal/api/v1` | REST handlers |

## Provider Contracts, Registry and SDK

Enrichment sources are also modelled as registered objects, separate from the enrichment chain itself.

**Contracts (`pkg/provider`).** A provider exposes an `Identity` (id, name, version, kind), the `Capabilities` it performs, and its `Health` (state, reason, retry-after). Five capabilities map to five interfaces: `search` → `Searcher`, `details` → `Detailer`, `availability` → `AvailabilityReporter`, `artwork` → `ArtworkLister`, `chat` → `Chatter`. Data types are `Query`, `Ref`, `Candidate`, `Record`, `Availability` and `Artwork`.

**Registry.** `Registry.Register` rejects, as hard errors, an empty id, a duplicate id, an unknown capability, and a capability the provider declares but does not implement (`Implements` is checked at registration, so a lying provider cannot fail deep inside a scan). `ByCapability` returns only enabled providers, ordered by `priority` ascending then `id` ascending — the id tie-break exists so the same configuration always yields the same call sequence. `SetEnabled`/`SetPriority` persist through the `Store` **before** mutating memory, so the running configuration can never disagree with what a restart will produce, and `Load` ignores persisted ids that no longer exist in the build.

`Enabled` and `Health` are separate facts in `provider.View`: a disabled provider whose credentials are rejected reports both.

**Defaults (`internal/providers`).** `DefaultRegistry(cfg, healthFn, opts…)` registers all seven adapters with priority constants: `tmdb` 10, `omdb` 20, `trakt` 30, `watchmode` 40, `simkl` 50, `fanart` 60, `llm` 100. A provider whose credentials are missing is registered *disabled with a reason* rather than omitted, so the gap is visible in the provider list. Simkl is registered disabled unconditionally (see [providers/simkl.md](providers/simkl.md)). Adapters map types and nothing else — no retry policy, no fallback decisions, so enrichment behaviour is unchanged.

**Persistence.** The `provider_settings` table stores operator overrides; `internal/db.ProviderSettingsStore` implements `provider.Store` as an idempotent UPSERT whose `COALESCE` clauses make a partial update partial. Nullable columns are the point: `NULL` means "the operator set no override here", which is not the same as `false` or `0`.

**HTTP surface.** `GET /api/v1/providers`, `GET /api/v1/providers/{id}`, `PATCH /api/v1/providers/{id}` (`enabled` and/or `priority`). The `health.reason` field is never empty for an unusable provider. These are additive: `/health` and `/api/v1/provider-states` keep their shapes.

**External providers (`pkg/plugin`).** Protocol v1 is newline-delimited JSON over a Unix socket: `{"protocol":"llm-catalog.provider.v1","id":N,"method":…,"params":{…}}` answered by `{"id":N,"result":…}` or `{"id":N,"error":{…}}`. Methods: `describe`, `health`, `search`, `details`, `availability`, `artwork`. Each line is capped at `MaxLineBytes` (1 MiB); a mismatched response id, an oversized line or a foreign protocol version is a protocol violation with its own error type, never a silent success. `plugin.Client` adapts it to the same `provider.Provider` interfaces; `plugin.Serve` is the reference server; `plugin.Suite` is reusable and runs against a real subprocess over a real socket (`pkg/plugin/testdata/plugin`).

**SDK (`pkg/sdk`).** `sdk.New(baseURL)` returns a client with the services `Movies`, `Versions`, `Providers` and `Assets`; non-2xx responses become `*sdk.APIError` and `sdk.IsNotFound` tests for a 404 without string matching. Its implementation imports only the standard library (`pkg/provider` is allowed but unused).

**Wiring.** `internal/providerruntime.RegisterDefaults` builds the adapters through `internal/providers.DefaultRegistry` and re-registers them, unchanged, into the caller's store-backed registry — the two owners (adapter wiring, persistence) are combined without either being modified. Both binaries use it: `cmd/api-gin` registers the seven built-ins and calls `Load` before serving, and `cmd/catalog` builds the same registry for the scan and for `catalog providers`, then installs `enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))`. The gate is read on every provider call, so an operator's decision takes effect on the next movie with no restart. A nil gate (a command with no database) means "enabled", preserving the behaviour that existed before the registry.

## Concurrency & Race-Condition Safety

- **Worker pool:** one bounded producer/consumer pipeline per endpoint (`runWorkerPool`). The producer walks directories breadth-first and emits video files; `scanner.worker_count` consumers (default 8) run the per-file pipeline. Endpoints themselves run concurrently, one goroutine each.
- **Root division:** `root_division_depth` (default 1 when unset) collects the directories at that depth and passes them to the producer as extra walk roots, so overlapping or duplicated subtrees are visited once (`dedupePaths` + a `visited` set). It does not pin a subtree to a specific worker.
- **Listing parallelism:** directory listings in one level run under a semaphore of `endpoint.max_concurrent_listings` (default 8); each level is joined before descending, so memory is proportional to a single level rather than the whole tree.
- **Database access:** SQLite with WAL mode via `db.Open` (a pool of 4 connections, `busy_timeout=10000`, `synchronous=NORMAL`, foreign keys on). Every write goes through `withWriteTx`, which holds `s.dbMu` for the whole transaction, so writes are serialised even though reads share the pool.
- **Write transactions per file:** three short ones — (1) movie upsert, (2) version insert as `processing_status = 'pending'`, (3) streams + assets + subtitles/matches + `scan_state` + derived `total_versions`, ending by flipping the version to `'complete'`. The flip is inside that same transaction (`db.UpdateProcessingStatusTx`), so `complete` means streams, assets, subtitles and scan state were all committed together — never a version marked complete before its rows existed. Asset generation (cover download, ffmpeg) deliberately runs *outside* any transaction, so the write lock is never held across a download or an encode. A run interrupted between (1) and (2) leaves a version-less movie (reclaimed by `db.DeleteOrphanMovies` at the start of the next `Scan`); one interrupted before (3) commits leaves a `pending` version, which a rescan retries instead of trusting.
- **Scan state:** one fingerprint row per **file** (`directory_path`, `file_path`, `fingerprint`, `scanned_at`) in the `scan_state` table, upserted inside transaction (3).
- **Rate limiting:** token-bucket limiter per API client to respect `rate_limit_per_second`.
- **LLM execution:** Strictly sequential — a `sync.Mutex` in `llm.Client` guards the whole `IdentifyMovie` call, so one provider request is in flight at a time. Fallback moves down the quality-ordered chain.

## Video Analysis Pipeline

Every video file that reaches the per-file pipeline is analysed, regardless of size:

1. `analyzer.AnalyzeVideo(ctx, share, filePath, fileSize)` starts a loopback HTTP server on `127.0.0.1:0` whose single `/media` handler serves the SMB handle through `http.ServeContent` — so it honours `Range` requests.
2. `ffprobe -v error -print_format json -show_format -show_streams -show_chapters` is pointed at that URL. ffprobe seeks only the header bytes it needs, typically a few megabytes, instead of the whole file. The 5-minute context timeout bounds the probe.
3. The probe JSON is parsed into `VideoAnalysis`: container format, duration, overall bitrate, the first video stream, and every audio and subtitle stream.
4. HDR is detected from the video stream's colour transfer/primaries (`Dolby Vision`, `HDR10` for SMPTE 2084/PQ, `HLG` for arib-std-b67).
5. `CalculateQuality` derives a label and score from resolution, codec, HDR type and the best audio codec (details below).

A probe failure is logged at `WARN` and the movie is still catalogued; the version row simply carries no analysis fields. Nothing in the pipeline aborts a movie because analysis failed.

### What is written to `movie_versions`

`quality_label`, `quality_score`, `container_format`, `overall_bitrate`, `duration_seconds`, `video_hdr`, `video_codec`, `video_profile`, `video_bitrate`, `video_framerate`, `video_resolution` (`WxH`), `video_colorspace`, `video_chroma` (pix_fmt), `audio_tracks` (JSON array), `subtitle_tracks` (JSON array), `analysis_version` (currently `1`), `analyzed_at` (RFC 3339 UTC).

### No size guard, for analysis or frames

The same loopback range server (`analyzer.ServeMedia`) feeds both ffprobe and ffmpeg, so neither path downloads or buffers the whole file and neither needs a size threshold. Frame extraction is intentionally *not* spread over the whole runtime: `samplePlan` emits at most 10 frames from an opening window clamped to 120 s (`frameSampleMaxFrames` / `frameSampleMaxWindowSeconds`), and the ffmpeg call is

```
ffmpeg -y -probesize <frameProbeSizeBytes> -analyzeduration <frameAnalyzeDurationUS> \
       -i <loopback URL> -t <windowSeconds> -an -sn \
       -vf fps=<frames>/<windowSeconds> -frames:v <frames> <pattern>
```

so the bytes read stay bounded no matter how long the film is. Frame extraction is skipped only when `assets.generate_video_thumbnails` is false or `ffmpeg` is missing from `PATH`.

### Quality scoring

`CalculateQuality` starts from a resolution base, classified by **width OR height** with tolerance so letterboxed releases are not downgraded: 4K (`>=3400w` or `>=1900h`) 100, 1440p (`>=2500w` or `>=1400h`) 85, 1080p (`>=1800w` or `>=1000h`) 70, 720p (`>=1200w` or `>=680h`) 50, SD 30. A 2.39:1 1080p release (1920x800..816) therefore scores as 1080p. On top of that it adds a codec bonus (AV1/HEVC +15, VP9 +10, H.264 +8), an HDR bonus (Dolby Vision +20, HDR10 +15, HLG +8) and the best single audio bonus (TrueHD +20, DTS-HD +15, DTS +10, AC3/EAC3 +8, AAC +5). The label is chosen from the same tolerance-based band plus the score, e.g. `4K Remux HDR` (>=160), `4K WEB-DL` (>=110), `1080p Remux` (>=140), `1080p BluRay` (>=120), `720p WEB-DL` (>=60), falling back to `4K WEBRip`, `1080p SDR`, `720p SDR`, or `SD`.

## Per-Stream Rows (`video_streams`)

In addition to the denormalised `audio_tracks`/`subtitle_tracks` JSON on the version row, the scanner writes **one `video_streams` row per video, audio and subtitle stream** of every analysed version (`db.InsertVideoStreamTx`, inside the same transaction as the version). This makes per-track queries possible — e.g. "every version with a TrueHD Atmos track in Bulgarian" or "versions whose only audio is 2.0 AAC" — without parsing JSON.

Columns: `stream_index`, `stream_type` (`video`|`audio`|`subtitle`), `codec_name`, `codec_long_name`, `profile`, `level`, `width`, `height`, `bitrate`, `framerate`, `channels`, `channel_layout`, `sample_rate`, `language` (defaults to `und`), `title`, `default_track`, `forced_track`, `hearing_impaired`, `pix_fmt`, `color_space`, `color_primaries`, `color_transfer`, `hdr_type`, `duration_seconds`, `tags` (JSON), `created_at`.

Indexes: `idx_video_streams_version`, `idx_video_streams_type`. Exposed by `GET /api/v1/versions/{id}/streams`.

### Deadlock Prevention

- Lock ordering: config (read-only after init) → DB writer mutex → scanner worker mutexes → LLM sequential mutex.
- No nested locks across workers; each worker owns its directory subtree exclusively.
- SQLite write transactions are kept short; reads use separate connections in WAL mode.

## Change Detection & Efficient Rescan

Each versioned movie file is fingerprinted by:

- Path
- Size
- Modification time
- Content hash — **only when `scanner.fast_scan` is false**. With `fast_scan: true` (the shipped default) the content hash is skipped because hashing means reading the whole file over SMB.

On rescan:

1. Walk directories, compare fingerprints against `scan_state`.
2. Skip a file when its fingerprint is unchanged **and** its version `processing_status` is already `complete`.
3. Re-process when the file is new, changed, or was left in a non-`complete` state (a `pending` version is retried, never trusted).
4. Also skip when the same fingerprint is already catalogued `complete` for another version (dedupe across endpoints).
5. Update `scan_state` atomically per file inside the same transaction as the version.

Orphan movies left by a hard interruption between the movie and version transactions are deleted at the start of every `Scan` (`db.DeleteOrphanMovies`), so `versions >= movies` holds and the next scan re-creates them cleanly.

## Database Schema

The live schema lives in `internal/db/schema.go` (the `Schema` DDL constant) and is applied by `db.Migrate` in `internal/db/queries.go`; `provider_state.go` adds its tables via `EnsureTables`. `Migrate` also dedupes `assets` before creating the `UNIQUE (version_id, path)` index (`idx_assets_version_path`), which cannot live in the DDL because older databases already contain duplicate rows. Eleven tables:

| Table | Purpose |
| --- | --- |
| `movies` | One row per canonical title, with TMDB/OMDB metadata and enrichment bookkeeping |
| `movie_versions` | One row per physical video file, with ffprobe analysis results |
| `video_streams` | One row per video/audio/subtitle stream of a version |
| `subtitles` | External subtitle files found next to a version |
| `subtitle_version_matches` | Many-to-many subtitle↔version matching with confidence and reason |
| `assets` | Every generated asset (cover, thumbnail, frame) with size/hash |
| `scan_state` | Last-seen fingerprint per file path, for rescan change detection |
| `scan_logs` | Per-endpoint scan events |
| `provider_state` | Per-provider health, cooldown and cumulative token/usage counters |
| `provider_events` | Append-only audit log of provider state changes and test calls |
| `provider_settings` | Operator overrides for a provider's `enabled` flag and `priority`; `NULL` means "no override" |

```sql
movies (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  canonical_title TEXT NOT NULL,
  original_title TEXT,
  alternative_titles TEXT,        -- JSON array
  year INTEGER, tmdb_id INTEGER, imdb_id TEXT, tvdb_id INTEGER,
  plot TEXT, tagline TEXT, language TEXT,
  origin_country TEXT,            -- JSON array
  genres TEXT, keywords TEXT, cast TEXT, crew TEXT,   -- JSON arrays
  actors TEXT,
  score_imdb REAL, score_rotten_tomatoes INTEGER, score_metacritic INTEGER, score_tmdb REAL,
  runtime INTEGER, certification TEXT,
  release_dates TEXT,             -- JSON
  watch_providers TEXT,           -- JSON
  poster_path TEXT, backdrop_path TEXT, logo_path TEXT, clearart_path TEXT, discart_path TEXT,
  local_poster_path TEXT, local_backdrop_path TEXT, local_logo_path TEXT,
  local_clearart_path TEXT, local_discart_path TEXT,
  enrichment_status TEXT DEFAULT 'pending',   -- pending | partial | complete
  enrichment_version INTEGER DEFAULT 1,
  last_enriched_at TEXT,
  enrichment_sources TEXT,        -- JSON array
  subtitle_languages TEXT, quality TEXT,
  total_versions INTEGER DEFAULT 0,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);

movie_versions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  movie_id INTEGER NOT NULL REFERENCES movies(id),
  endpoint_id TEXT NOT NULL,
  directory_path TEXT NOT NULL, file_path TEXT NOT NULL, remote_url TEXT NOT NULL,
  quality TEXT,
  quality_label TEXT, quality_score INTEGER,
  subtitle_languages TEXT,
  cover_path TEXT, thumbnail_low_path TEXT, thumbnail_high_path TEXT, frame_paths TEXT,
  fingerprint TEXT,
  video_codec TEXT, video_profile TEXT, video_bitrate INTEGER,
  video_framerate REAL, video_resolution TEXT, video_hdr TEXT,
  video_colorspace TEXT, video_chroma TEXT,
  audio_tracks TEXT,              -- JSON array
  subtitle_tracks TEXT,           -- JSON array
  chapters TEXT,                  -- JSON
  container_format TEXT, overall_bitrate INTEGER, duration_seconds REAL,
  analysis_version INTEGER DEFAULT 1,
  analyzed_at TEXT,
  processing_status TEXT DEFAULT 'pending',   -- pending | complete | failed
  processing_started_at TEXT, processing_completed_at TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);

video_streams (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  version_id INTEGER NOT NULL REFERENCES movie_versions(id),
  stream_index INTEGER NOT NULL,
  stream_type TEXT NOT NULL,      -- 'video' | 'audio' | 'subtitle'
  codec_name TEXT, codec_long_name TEXT, profile TEXT, level TEXT,
  width INTEGER, height INTEGER, bitrate INTEGER, framerate REAL,
  channels INTEGER, channel_layout TEXT, sample_rate INTEGER,
  language TEXT, title TEXT,
  default_track BOOLEAN, forced_track BOOLEAN, hearing_impaired BOOLEAN,
  pix_fmt TEXT, color_space TEXT, color_primaries TEXT, color_transfer TEXT,
  hdr_type TEXT, duration_seconds REAL,
  tags TEXT,                      -- JSON
  created_at TEXT NOT NULL
);
```

```sql
subtitles (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  version_id INTEGER NOT NULL REFERENCES movie_versions(id),
  movie_id INTEGER NOT NULL REFERENCES movies(id),
  language TEXT, path TEXT, format TEXT,
  content TEXT,
  created_at TEXT NOT NULL
);

subtitle_version_matches (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  subtitle_id INTEGER NOT NULL REFERENCES subtitles(id),
  version_id INTEGER NOT NULL REFERENCES movie_versions(id),
  match_confidence REAL NOT NULL DEFAULT 1.0,
  match_reason TEXT NOT NULL DEFAULT 'filename_match',
  match_type TEXT,                -- external_filename | internal_stream | content_hash | llm
  external_file_path TEXT, internal_stream_index INTEGER,
  language_confirmed TEXT, content_hash TEXT,
  created_at TEXT NOT NULL,
  UNIQUE(subtitle_id, version_id)
);

assets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  version_id INTEGER NOT NULL REFERENCES movie_versions(id),
  type TEXT NOT NULL,             -- cover | thumbnail_low | thumbnail_high | frame
  path TEXT NOT NULL, width INTEGER, height INTEGER, file_size INTEGER, sha256 TEXT,
  created_at TEXT NOT NULL
);

scan_state (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  directory_path TEXT NOT NULL, file_path TEXT NOT NULL,
  fingerprint TEXT NOT NULL, scanned_at TEXT NOT NULL,
  UNIQUE(directory_path, file_path)
);

scan_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  endpoint_id TEXT,
  event TEXT,                     -- started | completed | error | recovered
  message TEXT,
  created_at TEXT NOT NULL
);

provider_state (
  provider_name TEXT PRIMARY KEY,
  state TEXT NOT NULL DEFAULT 'healthy',   -- healthy | cooling_down | testing | auth_failed
  cooldown_until TEXT NOT NULL,
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  last_error_code INTEGER, last_error_message TEXT,
  last_success_at TEXT, last_failure_at TEXT, admin_notified_at TEXT,
  retry_count INTEGER NOT NULL DEFAULT 0,
  total_requests INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  total_prompt_tokens INTEGER NOT NULL DEFAULT 0,
  total_completion_tokens INTEGER NOT NULL DEFAULT 0,
  total_failures INTEGER NOT NULL DEFAULT 0,
  total_auth_failures INTEGER NOT NULL DEFAULT 0,
  total_rate_limits INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);

provider_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_name TEXT NOT NULL,
  event_type TEXT NOT NULL,       -- state_transition | cooldown_start | cooldown_end
                                  -- | test_call | test_success | test_failure | admin_notified
  old_state TEXT, new_state TEXT,
  error_code INTEGER, error_message TEXT,
  cooldown_seconds INTEGER, retry_count INTEGER,
  created_at TEXT NOT NULL
);

provider_settings (
  provider_id TEXT PRIMARY KEY,
  enabled INTEGER,                -- NULL means "the operator set no override"
  priority INTEGER,               -- NULL means "the operator set no override"
  updated_at TEXT NOT NULL
);
```

## Provider State & Token Accounting

`db.ProviderStateManager` is created by `cmd/catalog` (`EnsureTables`) and by the API when serving `/api/v1/provider-states`.

- Providers tracked: `tmdb`, `omdb`, `fanarttv`, `watchmode`, `trakt`, `simkl`, `llm`, `deepseek`.

### States and what each one means for a scan

| State | Meaning for the scan |
| --- | --- |
| `healthy` | Called normally. Set by every successful call and by every *not found* answer. |
| `cooling_down` | Skipped without an HTTP call until `cooldown_until`. Entered on a transient fault. |
| `testing` | Declared and accepted by all consumers, but never entered today — the test-call helpers have no callers (see [Known gaps](#known-gaps--non-claims)). |
| `auth_failed` | Skipped until `cooldown_until` (24 h), then auto-reset to `cooling_down` by `IsProviderReady` and tried again. |

### Failure classification

- **Not found is not a failure.** `errNotFound` distinguishes "the provider answered correctly and has no match" from a real fault (TMDB: zero or undisambiguable results; OMDB: `Movie not found!` / `Incorrect IMDb ID.`). Not-found calls record `UpdateProviderStateAfterSuccess`; only genuine faults record a failure. Charging misses as failures burned `consecutive_failures`, tripped the cooldown, and then silently skipped that provider for unrelated titles for the rest of the scan.
- **Terminal faults take the long cooldown.** `400`, `401`, `403`, `404`, `412` and `422` are configuration/contract faults that cannot self-heal mid-scan, so `UpdateProviderStateAfterFailure` sets `auth_failed` with a 24-hour `cooldown_until` (and still increments `total_auth_failures`) rather than an exponential backoff that keeps retrying a broken endpoint. `401`/`403` are credential faults; `400`/`404`/`412`/`422` are request-contract faults.
- **Transient faults** use exponential backoff: `base << (consecutive_failures-1)`, capped at 300 s (`MaxCooldownSeconds`).
- **Base cooldown per provider** (`ProviderStateConstants`): 1 s for the metadata providers and `deepseek`; 5 s for `llm`.
- **Attribution follows the faulting provider.** Stage 3 resolves the LLM-identified title through TMDB, so a TMDB *miss* there is recorded as an LLM **success**, not an LLM failure.

### Counters

- Written by the LLM client only (`recordTokenUsage`): `total_requests`, `total_tokens`, `total_prompt_tokens`, `total_completion_tokens`.
- Written by `UpdateProviderStateAfterFailure` for every provider: `total_failures`, and `total_auth_failures` on the terminal path.
- `total_rate_limits` exists in the schema but nothing increments it; metadata providers therefore keep `total_requests = 0` no matter how many lookups they served.

### Audit log reality

`provider_events` in practice receives `state_transition`, `cooldown_start` and `admin_notified`. `cooldown_end`, `test_call`, `test_success` and `test_failure` are declared but never written — the test-call path has no callers.

`GET /api/v1/provider-states` exposes the per-provider view (`provider_name`, `state`, `cooldown_until`, `consecutive_failures`, `last_error_code`, `last_error_message`, `last_success_at`, `last_failure_at`, `retry_count`); the cumulative counters are not part of that response and have to be read from SQLite.

Fanart.tv is the exception that proves the rule: `enrichArtwork` swallows its errors and never touches `provider_state`, so Fanart health is not observable there.

See [configuration.md](configuration.md#llmyaml) for the LLM chain and [api-integration.md](api-integration.md#provider-health-and-audit-tables) for the provider table contract.

## LLM Gating

There are **two** LLM entry points, and only the second is the fallback stage of the enrichment chain.

1. **Scanner identification (before enrichment).** `processVideoFile` only reaches it when `parser.ParseFilename` confidence is below `scanner.metadata_confidence_threshold` *and* the ffprobe tag cross-check (`opencvCrossCheck`, which reads `format_tags=title`/`comment`) does not reach that threshold either. The scanner then calls `llm.Client.IdentifyMovie` under `scanner.llmMu` and passes the returned title/year to `Enricher.Enrich`. Note that `opencvCrossCheck` invokes ffprobe on the share-relative path rather than the loopback URL, so on an SMB-only library it normally finds no tags and the LLM branch is taken.
2. **Enricher stage 3 (after TMDB and OMDB).** `Enrich` asks the LLM only when stages 1–2 produced no `acceptMovie`-passing result **and** the `parsed.Confidence` it was called with is below `metadata_confidence_threshold`. A filename that cleared the threshold never triggers it. Stage 3 then resolves the title the LLM named through TMDB, so it succeeds only when TMDB has that record.

Either way `llm.Client.IdentifyMovie` walks the enabled providers in `quality_score` descending order, one request at a time, skipping any provider in cooldown or `auth_failed`. A result whose confidence is below `fallback_below_quality_score/100` is rejected and the next provider is tried.

## Assets

Generated covers, thumbnails, and frames are written under `<storage.base_dir>/assets` (default `/mnt/DATA7TB/llm_catalog/assets`) and are **git-ignored** — they are never written into the repository. The tree is re-creatable from provider metadata plus the source media. Each `movie_versions` row references its asset paths, and each generated file is also recorded in the `assets` table.

All persistent locations — catalogue DB, asset tree, logs, rescan state, and scratch space — resolve from the single `storage` config section, with the legacy `database.path` / `assets.root` keys honoured as overrides. See [configuration.md — storage](configuration.md#storage) and [operations.md — Disk Layout and Disk-Safety](operations.md#disk-layout-and-disk-safety). Video is streamed to `ffprobe`/`ffmpeg` over a loopback `Range` server rather than downloaded, so on-disk growth is bounded by cover art and frames only.

## Endpoints & Remote URLs

Each `movie_versions` row stores `remote_url` — the endpoint root + path — enabling direct access to each version from its original location.

Only `smb://` roots are supported. The scanner rejects any other root with `unsupported endpoint type %q: only smb:// roots supported in Phase 1`, so the `type` field is informational today.

## Known gaps / non-claims

Behaviours this document deliberately does not claim:

- `scan_logs` is never written (`db.LogScanEvent` has no callers), so "one row per endpoint event" does not happen today.
- `movies.origin_country` exists in the schema but no query populates it, and `GET /api/v1/movies/{id}` does not select it, so it is always empty in responses.
- `storage.state_file` / `rescan.state_file` are resolved but never written; change detection reads the `scan_state` table only.
- `scanner.hash_algorithm` is parsed but unused — the content fingerprint hash is always SHA-256.
- `database.max_open_connections` / `max_idle_connections` are parsed but unused; `db.Open` hardcodes a pool of 4.
- Frame sampling covers an opening window only (≤120 s), not the whole runtime. It is a contact sheet, not full-film coverage.
- Only `smb://` roots scan. FTP/NFS/HTTPS/WebDAV endpoints are future work.
- Phase 2 clients (anything reading the DB or API) do not exist in this repository.
- The `testing` state, the `cooldown_end` / `test_call` / `test_success` / `test_failure` event types and the test-call helpers are declared but never exercised: no code sets `testing` or writes those events.
- `provider_state.total_requests` is incremented by the LLM client only; metadata providers never increment it, and `total_rate_limits` is never incremented at all.
- Fanart.tv failures are swallowed by `enrichArtwork` and never recorded in `provider_state`, so that provider's health is not observable.
- Trakt and Watchmode issue valid requests at the last live scan (Trakt resolves a TMDB id through `/search/tmdb/{id}?type=movie`, Watchmode does `/v1/search/` then `/v1/title/{id}/details/`) and contributed fields. Simkl's contract is implemented but the configured key is Trakt's, so the live service rejects it; it stays registered disabled. Fanart.tv contributes no live artwork.
- Enrichment still calls the concrete clients, but now consults the registry first: `Enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))` is installed by `cmd/catalog`, so a disabled provider is skipped before its HTTP call. Selection *order* is not taken from the registry yet — the enricher's stage order is hard-coded — only enablement is.
- External providers are installed by configuration and load at startup: `external_providers` in `config.yaml` names each socket, and `internal/providerruntime.RegisterExternal` dials it, validates the manifest and registers it with `source: "external"`. A provider that cannot be loaded is listed as `unavailable` with a reason rather than omitted, and a duplicate id fails startup. What is *not* true yet: a scan does not call it — the enricher's stages are hard-coded in `internal/metadata`, which never queries `Registry.ByCapability` — so a registered external provider is listed, ordered and probeable but not exercised by enrichment.
- `pkg/sdk` is tested against `httptest` servers that emit the handlers' JSON; the live-service check is `cmd/smoketest`, which is not part of `make ci`.

## Phases

- **Phase 1 (this build):** Scanner, DB, ffprobe video analysis, per-stream rows, metadata enrichment, assets, LLM gating, SMB support, REST API.
- **Phase 2:** Client applications reading from the DB (TBD).
