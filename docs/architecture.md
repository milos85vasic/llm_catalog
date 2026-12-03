# Architecture

## Overview

The Movie Catalog Utility is a single Go binary (`catalog`) driven by a bash wrapper (`catalog-scan`). It scans SMB (SMV) network shares recursively, analyses every video with ffprobe, detects movies, enriches metadata via TMDB/OMDB plus a set of merge providers, generates thumbnails, and persists to SQLite.

## Modules

| Module | Responsibility |
| --- | --- |
| `cmd/catalog` | CLI entry point, command dispatch (`scan`, `rescan`, `reset-db`, `status`, `version`) |
| `cmd/api-gin` | Canonical REST API server (Gin Gonic over h2c HTTP/2), `/api/v1/*` |
| `cmd/api` | Legacy `net/http` server, `/api/*` without the `v1` prefix, on-demand cover resizing |
| `internal/config` | Loads `config.yaml`, validates, exposes config structs |
| `internal/db` | SQLite schema, migrations, queries, transactions, provider state manager |
| `internal/scanner` | Recursive SMB walker, change detection, worker pool, root division, per-file pipeline |
| `internal/analyzer` | ffprobe video analysis over a loopback HTTP range server; quality scoring, HDR detection |
| `internal/metadata` | TMDB/OMDB/Fanart.tv/Watchmode/Trakt/Simkl clients, enrichment chain |
| `internal/llm` | Provider chain, sequential execution, cooldown/backoff, token accounting |
| `internal/assets` | Cover download + validation, thumbnails, ffmpeg frame extraction |
| `internal/parser` | Filename parsing (title, year, quality, source, codec) and confidence scoring |
| `internal/smb` | go-smb2 SMB client helpers |
| `internal/api/v1` | REST handlers |

## Concurrency & Race-Condition Safety

- **Worker pool:** `scanner.worker_count` goroutines, each assigned a directory subtree divided at `root_division_depth`.
- **Root division:** The root is split into N chunks by walking to `root_division_depth`, then each chunk is assigned to one worker. This avoids re-walking shared prefixes.
- **Database access:** SQLite with WAL mode; a single writer connection with mutex-protected writes. All mutations go through serialized transactions.
- **Scan state:** Per-directory fingerprints (path + size + mtime + hash) stored in `scan_state`. Updated atomically per directory.
- **Rate limiting:** Token-bucket limiter per API (TMDB/OMDB) to respect `rate_limit_per_second`.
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

The same loopback range server (`analyzer.ServeMedia`) feeds both ffprobe and ffmpeg. Frames are extracted with `ffmpeg -i <loopback URL> -vf fps=1/<frame_sample_interval_seconds> -frames:v 10`, so neither path downloads or buffers the whole file and neither needs a size threshold. Frame extraction is skipped only when `assets.generate_video_thumbnails` is false or `ffmpeg` is missing from `PATH`.

### Quality scoring

`CalculateQuality` starts from a resolution base (4K 100, 1440p 85, 1080p 70, 720p 50, SD 30), then adds a codec bonus (AV1/HEVC +15, VP9 +10, H.264 +8), an HDR bonus (Dolby Vision +20, HDR10 +15, HLG +8) and the best single audio bonus (TrueHD +20, DTS-HD +15, DTS +10, AC3/EAC3 +8, AAC +5). The label is chosen by resolution band and score, e.g. `4K Remux HDR` (>=160), `4K WEB-DL` (>=110), `1080p Remux` (>=140), `1080p BluRay` (>=120), `720p WEB-DL` (>=60), falling back to `4K WEBRip`, `1080p SDR`, `720p SDR`, or `SD`.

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
3. Re-process when the file is new, changed, or was left in a non-`complete` state.
4. Also skip when the same fingerprint is already catalogued `complete` for another version (dedupe across endpoints).
5. Update `scan_state` atomically per file inside the same transaction as the version.

## Database Schema

The live schema lives in `internal/db/schema.go` (`Migrate`) plus `provider_state.go` (`EnsureTables`). Ten tables:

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
  enrichment_status TEXT DEFAULT 'pending',   -- pending | complete | failed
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
  type TEXT NOT NULL,             -- cover | thumbnail-low | thumbnail-high | frame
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
```

## Provider State & Token Accounting

`db.ProviderStateManager` is created by `cmd/catalog` (`EnsureTables`) and by the API when serving `/api/v1/provider-states`.

- Providers tracked: `tmdb`, `omdb`, `fanarttv`, `watchmode`, `trakt`, `simkl`, `llm`, `deepseek`.
- Base cooldown per provider (`ProviderStateConstants`): 1 s for the metadata providers and `deepseek`; 5 s for `llm`.
- Backoff on repeated failures is `base << (consecutive_failures-1)`, capped at 300 s (`MaxCooldownSeconds`).
- `auth_failed` is auto-reset after a 24-hour cooldown; until then the provider is skipped.
- Every state change, cooldown boundary and test call is appended to `provider_events` for audit.

See [configuration.md](configuration.md#llmyaml) for the LLM chain and [api-integration.md](api-integration.md#provider-health-and-audit-tables) for the provider table contract.

## LLM Gating

LLM is invoked **only** when all three hold:
1. `parser.ParseFilename` confidence is below `scanner.metadata_confidence_threshold`, AND
2. the ffprobe tag cross-check (`opencvCrossCheck`, which reads `format_tags=title`/`comment`) does not reach that threshold either, AND
3. TMDB and OMDB both failed to produce a validated movie.

When invoked, `llm.Client.IdentifyMovie` walks the enabled providers in `quality_score` descending order, one request at a time, skipping any provider in cooldown or `auth_failed`. A result whose confidence is below `fallback_below_quality_score/100` is rejected and the next provider is tried.

## Assets

Generated covers, thumbnails, and frames are written under `<storage.base_dir>/assets` (default `/mnt/DATA7TB/llm_catalog/assets`) and are **git-ignored** — they are never written into the repository. The tree is re-creatable from provider metadata plus the source media. Each `movie_versions` row references its asset paths, and each generated file is also recorded in the `assets` table.

All persistent locations — catalogue DB, asset tree, logs, rescan state, and scratch space — resolve from the single `storage` config section, with the legacy `database.path` / `assets.root` keys honoured as overrides. See [configuration.md — storage](configuration.md#storage) and [operations.md — Disk Layout and Disk-Safety](operations.md#disk-layout-and-disk-safety). Video is streamed to `ffprobe`/`ffmpeg` over a loopback `Range` server rather than downloaded, so on-disk growth is bounded by cover art and frames only.

## Endpoints & Remote URLs

Each `movie_versions` row stores `remote_url` — the endpoint root + path — enabling direct access to each version from its original location.

Only `smb://` roots are supported. The scanner rejects any other root with `unsupported endpoint type %q: only smb:// roots supported in Phase 1`, so the `type` field is informational today.

## Phases

- **Phase 1 (this build):** Scanner, DB, ffprobe video analysis, per-stream rows, metadata enrichment, assets, LLM gating, SMB support, REST API.
- **Phase 2:** Client applications reading from the DB (TBD).
