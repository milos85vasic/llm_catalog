# Configuration Reference

Two configuration files drive the utility:

- `config.yaml` — runtime configuration (endpoints, DB, assets, scanner, providers, logging). **Git-ignored.**
- `llm.yaml` — LLM provider chain. **Git-ignored.**

Committed templates: `config.yaml.example` and `llm.yaml.example`. Copy them and fill in your own values. Neither file is optional: `config.Load("config.yaml")` and `llm.LoadLLMConfig(cfg.LLM.ConfigPath)` are both fatal on a missing file.

Assets are **git-ignored** (`assets/*` with only `assets/.gitkeep` versioned) and regenerated locally — see [operations.md](operations.md).

## config.yaml

### endpoints (list)

One or more endpoints to scan. All **enabled** endpoints are merged into a single consistent catalogue. A disabled endpoint is skipped but never deleted: data from a previously-scanned endpoint survives disabling it.

| Field | Type | Description |
|-------|------|-------------|
| id | string | Unique endpoint identifier (stored as `movie_versions.endpoint_id`) |
| name | string | Human-readable name |
| type | string | Informational protocol label — write `smb`. It is never matched: the scanner only checks that `root` begins with `smb://` and rejects anything else |
| root | string | Root to scan recursively, e.g. `smb://host/share/path` |
| username | string | Auth username |
| password | string | Auth password (set in local `config.yaml` — never commit it) |
| domain | string | SMB domain (may be empty) |
| workgroup | string | SMB workgroup (may be empty) |
| port | int | Parsed but unused — the port comes from the `smb://host:port/share` root URL and defaults to 445 |
| timeout_seconds | int | SMB operation timeout. Defaults to 30 s when unset or 0 |
| max_concurrent_listings | int | Parallel directory listings per endpoint. Defaults to 8 when unset or <= 0 |
| enabled | bool | Whether this endpoint is scanned. The zero value is `false`, so set it explicitly |
| retry_count | int | SMB dial and share-mount attempts per endpoint. Defaults to 3 when unset or <= 0 |
| retry_delay_seconds | int | Fixed sleep between retry attempts. Defaults to 5 when unset or <= 0 |

### storage

Single knob for every growing, at-scale location. Defaults put the whole footprint on the large data volume (`/mnt/DATA7TB/llm_catalog`) — never on the repository or the root filesystem, which is full on the reference workstation. See [operations.md — Disk Layout and Disk-Safety](operations.md#disk-layout-and-disk-safety).

| Field | Type | Description |
|-------|------|-------------|
| base_dir | string | Root for all storage. Default `/mnt/DATA7TB/llm_catalog` |
| database_path | string | SQLite catalogue file. Default `<base_dir>/data/movie_catalog.sqlite` |
| assets_root | string | Cover art, thumbnails, frames. Default `<base_dir>/assets` |
| temp_dir | string | Large scratch files (ffmpeg/analysis work dirs). Default `<base_dir>/tmp`. Export `TMPDIR` to this value for long scans |
| logs_dir | string | Rotated log directory. Default `<base_dir>/logs` |
| state_file | string | Incremental rescan state. Default `<base_dir>/state/scan_state.json` |

Precedence, most specific first — a per-component key always beats the storage-section default:

| Location | Precedence |
|---|---|
| catalogue DB | `database.path` → `storage.database_path` → `<base_dir>/data/movie_catalog.sqlite` |
| asset tree | `assets.root` → `storage.assets_root` → `<base_dir>/assets` |
| logs | `logging.output` → `storage.logs_dir` → `<base_dir>/logs/catalog.log` |
| rescan state | `rescan.state_file` → `storage.state_file` → `<base_dir>/state/scan_state.json` |
| scratch | `storage.temp_dir` → `<base_dir>/tmp` |
| base | `storage.base_dir` → `/mnt/DATA7TB/llm_catalog` |

The legacy values `./data/movie_catalog.sqlite`, `./assets`, `./logs/catalog.log` and `./data/scan_state.json` are treated as **“not set”**, so an existing `config.yaml` that predates the `storage` section transparently follows it. Any other value is honoured as an explicit override. Leaving `database.path` and `assets.root` empty is the recommended configuration.

Behaviour details:

- Relative paths resolve against the **current working directory** and are then made absolute, so a later `chdir` cannot relocate storage behind your back.
- A leading `~` expands to `$HOME`.
- `validate()` resolves and defaults these paths but **creates nothing** — the DB and asset layers create directories.
- `validate()` logs a warning (it does not fail) when a path resolves to `/`, under `/tmp`, or under one of `/usr`, `/etc`, `/bin`, `/sbin`, `/lib`, `/lib64`, `/sys`, `/proc`, `/boot`, `/dev`, `/run`, `/srv`, `/opt`. Warnings are also exposed on `Config.Warnings`. `/var` and `/var/lib` are **not** in that list, so they warn only by operator judgement — do not point storage there.
- The resolved values are mirrored back into the `storage` struct, so the effective config is inspectable from `storage` alone.
- To see what a given `config.yaml` actually resolves to, run `./catalog-scan paths` (or `./catalog paths`) — it prints the resolved database, assets, temp, logs, state and base locations as `KEY=value` lines. See [operations.md — Resolving storage paths](operations.md#resolving-storage-paths-catalog-paths).

```yaml
storage:
  base_dir: "/mnt/DATA7TB/llm_catalog"
  database_path: ""        # default: <base_dir>/data/movie_catalog.sqlite
  assets_root: ""          # default: <base_dir>/assets
  temp_dir: ""             # default: <base_dir>/tmp — export TMPDIR here
```

### database

| Field | Type | Description |
|-------|------|-------------|
| path | string | SQLite DB file path. Leave empty to use `<storage.base_dir>/data/movie_catalog.sqlite`; a non-empty value (other than the legacy `./data/movie_catalog.sqlite`) overrides the storage section |
| wal_mode | bool | Parsed but **unused**: `db.Open` always opens the database with `journal_mode(WAL)`. Set the journal behaviour outside the config if you ever need to change it |
| max_open_connections | int | Parsed but **unused** — `db.Open` hardcodes a pool of 4 connections |
| max_idle_connections | int | Parsed but **unused** — `db.Open` hardcodes 4 idle connections |

### assets

| Field | Type | Description |
|-------|------|-------------|
| root | string | Assets root. Leave empty to use `<storage.base_dir>/assets`; a non-empty value (other than the legacy `./assets`) overrides the storage section |
| covers_dir | string | Covers subdirectory (default `covers`) |
| thumbnails_dir | string | Thumbnails subdirectory (default `thumbnails`) |
| frames_dir | string | Video frames subdirectory (default `frames`) |
| cover_size | string | Cover resolution. `original` (the default) downloads the highest-resolution TMDB poster, suitable for 4k/8k backgrounds; clients resize/cache to optimized sizes |
| thumbnail_low_height | int | Low-quality thumbnail height (px) |
| thumbnail_high_height | int | High-quality thumbnail height (px) |
| thumbnail_quality | int | JPEG quality 1–100 |
| thumbnail_format | string | Parsed but **unused** — thumbnails are always JPEG (`thumb_low_<id>.jpg`, `thumb_high_<id>.jpg`) |
| generate_video_thumbnails | bool | Extract frames via ffmpeg |
| frame_sample_interval_seconds | int | Requested spacing between samples. `samplePlan` wants `10 × interval` seconds of runtime but clamps it to 120 s, then recomputes the spacing from that window: an interval up to 12 s is honoured, and anything larger just packs the same 10 frames closer together inside the 120 s window |

Frame extraction does **not** require downloading the file: ffmpeg reads it through the same loopback `Range` server used for analysis, so there is no size threshold. Frames are skipped only when `generate_video_thumbnails` is false or `ffmpeg` is not on `PATH`.

### scanner

| Field | Type | Description |
|-------|------|-------------|
| worker_count | int | Per-file worker-pool size, one pool per endpoint. `validate()` sets it to 8 when unset or <= 0, so the `min(8, NumCPU)` fallback inside `scanWorkerCount` only applies when the config was never validated (unit tests) |
| root_division_depth | int | Depth whose directories become extra producer roots for the walk (default 1 when unset or <= 0). They feed the same worker pool; they are not pinned to individual workers |
| skip_unchanged | bool | Skip unchanged files on rescan (parsed; change detection is driven by the `scan_state` table) |
| hash_algorithm | string | Parsed but **unused**: the content hash (computed only when `fast_scan: false`) is always SHA-256 |
| fast_scan | bool | Skip the content hash. The fingerprint becomes a local SHA-256 of `path\|size\|mtime`, so the file is never read over SMB just to hash it |
| video_extensions | list | Video file extensions to detect |
| subtitle_extensions | list | Subtitle file extensions to detect |
| metadata_confidence_threshold | float64 | Parser confidence at or above which the filename result is trusted without an LLM call. The scanner falls back to 0.7 when unset or <= 0 |

### tmdb

| Field | Type | Description |
|-------|------|-------------|
| api_key | string | TMDB API v3 key |
| api_read_access_token | string | TMDB read access token (Bearer auth) |
| base_url | string | `https://api.themoviedb.org/3` |
| image_base_url | string | `https://image.tmdb.org/t/p` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max TMDB requests/sec. Defaults to 4 when unset or <= 0 |
| enable_omdb_fallback | bool | Parsed but **unused** — the OMDB stage runs whenever OMDB has a key configured, regardless of this flag |

### omdb

| Field | Type | Description |
|-------|------|-------------|
| api_keys | list | OMDB API keys. Multiple keys are rotated on 401/403/rate-limit. OMDB is the **only** provider with multi-key rotation |
| api_key | string | Deprecated single key, used only when `api_keys` is empty |
| base_url | string | `https://www.omdbapi.com/` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max OMDB requests/sec |

### fanart_tv

| Field | Type | Description |
|-------|------|-------------|
| api_key | string | Fanart.tv API key. When empty, artwork enrichment is skipped entirely |
| base_url | string | `https://webservice.fanart.tv/v3` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max Fanart.tv requests/sec |

### watchmode

| Field | Type | Description |
|-------|------|-------------|
| api_key | string | Watchmode API key. Single key only — there is no `api_keys` list |
| base_url | string | `https://api.watchmode.com` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max Watchmode requests/sec |

### trakt

| Field | Type | Description |
|-------|------|-------------|
| client_id | string | Trakt.tv client ID |
| client_secret | string | Trakt.tv client secret |
| base_url | string | `https://api.trakt.tv` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max Trakt requests/sec |

### simkl

| Field | Type | Description |
|-------|------|-------------|
| client_id | string | Simkl client ID |
| client_secret | string | Simkl client secret |
| base_url | string | `https://api.simkl.com` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max Simkl requests/sec |

### external_providers (list)

Out-of-process providers loaded at startup. **Optional**: an absent section means no external
providers, which is exactly the behaviour every deployment had before the key existed.

| Field | Type | Description |
|-------|------|-------------|
| id | string | **Required.** The key the provider is registered, listed and addressed under, and the key the persisted enable/priority overrides are stored against. It must equal the `id` the provider declares in its own `describe` manifest — a mismatch is refused at load, naming both values |
| socket | string | **Required.** Unix socket path the provider listens on. No default: guessing one would connect the service to whichever process happened to own it. Resolved like every other path in `internal/config` (`~` expands, relative paths resolve against the working directory then become absolute). No warning is raised for `/tmp` the way storage paths raise one — a socket there is legitimate and holds no catalogue data |
| priority | int | Ordering key among providers sharing a capability; lower runs first. `0` or absent means unset and resolves to `DefaultExternalPriority` (70), which places a community provider after every built-in (`tmdb` 10 … `fanart` 60) and before the LLM fallback (100). Use `1` for the front of the queue; `0` cannot be expressed |
| enabled | bool | **Starting** state only. Absent means enabled — naming a provider in this list is the statement that it should be used. The field is a pointer, so an absent key stays distinguishable from an explicit `false` and a provider can be pre-provisioned switched off. A later `PATCH /api/v1/providers/{id}` is persisted and applied **over** this value, so a provider disabled through the API stays disabled across a restart |

Validation is shape-only. `validate()` rejects an entry with no `id`, an entry with no
`socket`, and two entries claiming one `id` (naming both), and applies the priority default.
It never dials or stats a socket: a provider being down is a runtime condition the service
reports as an `unavailable` registry entry, not a reason to refuse to start.

Precedence for the enabled flag, highest first: a persisted `provider_settings` override
(written by `PATCH /api/v1/providers/{id}` or `catalog providers enable|disable <id>`) → this
`enabled` key → enabled.

What happens to a configured provider at startup:

- The socket is dialled, `describe` is fetched and the manifest validated (non-empty id, a
  protocol version this build speaks, a known capability vocabulary, and every declared
  capability backed by a v1 method). Bounded by a 5 s per-provider budget, so a peer that
  accepts and never answers cannot hang startup.
- On success it is registered with `source: "external"` and appears in
  `GET /api/v1/providers` beside the built-ins.
- On failure the service still starts and the provider is still listed, with
  `health.state: "unavailable"` and the socket and failure in `health.reason`. It declares no
  capabilities, so nothing routes work to it. This is distinct from `"disabled"`, which
  would say an operator switched it off.
- A duplicate id — including one that collides with a built-in — **fails startup** and names
  both sides. Two providers claiming one identity is the one condition no ordering can
  resolve honestly.

```yaml
external_providers:
  - id: python-reference
    socket: /run/user/1000/llm-catalog-python.sock
    priority: 70
    enabled: true
```

See [`providers/plugin-protocol.md`](providers/plugin-protocol.md) for the protocol a provider
must speak, and `examples/providers/python/` for a working one. A registered external provider
is listed, ordered and probeable with `catalog providers probe <id>`, but the scan's enrichment
stages in `internal/metadata` do not consult the registry yet, so it is not called during a
scan.

### llm

Client wiring only. `internal/llm` takes its HTTP timeout and retry budget from `llm.yaml`'s `execution:` block, not from here.

| Field | Type | Description |
|-------|------|-------------|
| config_path | string | Path to `llm.yaml`. Required and fatal if missing |
| sequential | bool | Strictly sequential LLM execution (the client serialises unconditionally) |
| max_concurrent | int | Parsed but unused — a `sync.Mutex` allows one request at a time |
| timeout_seconds | int | Parsed; the effective timeout comes from `llm.yaml` `execution.timeout_seconds` |
| max_retries | int | Parsed; the effective budget comes from `llm.yaml` `execution.max_retries` |
| only_on_ambiguous | bool | Only invoke LLM when deterministic detection fails |

### opencv

Parsed but not consumed by the current scanner. The "deterministic cross-check" that runs before the LLM is `opencvCrossCheck`, which reads ffprobe `format_tags=title`/`comment` — it does not load OpenCV or extract frames.

| Field | Type | Description |
|-------|------|-------------|
| enabled | bool | Parsed, unused |
| library_path | string | Parsed, unused |
| extract_frames | bool | Parsed, unused |
| frames_per_video | int | Parsed, unused |
| deterministic_threshold | float64 | Parsed, unused — use `scanner.metadata_confidence_threshold` |

### rescan

| Field | Type | Description |
|-------|------|-------------|
| full_rescan_hours | int | Intended full-rescan interval (0 = changed-only); not enforced today |
| detect_changes | bool | Intended change-detection toggle; not enforced today |
| state_file | string | Intended scan-state path; scan state actually lives in the `scan_state` table |

### logging

| Field | Type | Description |
|-------|------|-------------|
| level | string | Parsed, unused — nothing installs a filtering handler |
| format | string | Parsed, unused — `slog`'s default text handler is used |
| output | string | Log file path |
| rotate_max_size_mb | int | Max log size before rotation |
| rotate_max_backups | int | Max rotated log files |

## llm.yaml

The chain is DeepSeek-first. Providers are filtered by `enabled: true` and then sorted by `quality_score` **descending** — the numeric score, not the file order, decides precedence. Execution is strictly sequential: one request in flight across the whole chain.

| Field | Type | Description |
|-------|------|-------------|
| providers[].name | string | Provider display name, also the `provider_state` key |
| providers[].type | string | `openai`, `anthropic`, `ollama`, `deepseek`. DeepSeek is OpenAI-compatible and is normally declared as `type: "openai"` with the DeepSeek `base_url` |
| providers[].base_url | string | API base URL (`https://api.deepseek.com/v1` for DeepSeek) |
| providers[].api_key | string | API key, or an empty string for local providers |
| providers[].model | string | Model identifier (`deepseek-chat`) |
| providers[].max_tokens | int | Max tokens |
| providers[].temperature | float | Sampling temperature |
| providers[].quality_score | int | Ordering key, higher first |
| providers[].enabled | bool | Disabled providers are never called and never enter the chain |

### execution

| Field | Type | Description |
|-------|------|-------------|
| sequential | bool | One request at a time (the client always serialises, regardless of this flag) |
| max_concurrent | int | Parsed but unused |
| timeout_seconds | int | Per-request HTTP timeout. Defaults to **60** when the key is absent |
| max_retries | int | Retries per provider. Defaults to **2** when the key is absent |
| fallback_below_quality_score | int | If a provider returns confidence below `value/100`, the next provider is tried |
| only_on_ambiguous | bool | Only invoke LLM on ambiguous content |

### Provider health, cooldown and token accounting

Cooldown and accounting are not configured in YAML — they are persisted in the database by `db.ProviderStateManager`:

- Base cooldown seconds: `1` for `tmdb`, `omdb`, `fanarttv`, `watchmode`, `trakt`, `simkl` and `deepseek`; `5` for `llm`.
- Transient-fault backoff: `base << (consecutive_failures - 1)`, capped at **300 s** (`MaxCooldownSeconds`).
- Terminal faults — `400`, `401`, `403`, `404`, `412`, `422` — are configuration/contract faults that cannot heal mid-scan, so they set `auth_failed` with a **24 h** cooldown instead of an exponential backoff.
- `auth_failed` providers are skipped and auto-reset after 24 hours.
- A not-found answer is recorded as a *success*, not a failure, so obscure titles cannot cool a provider down.
- Cumulative counters on `provider_state`: `total_requests`, `total_tokens`, `total_prompt_tokens`, `total_completion_tokens`, `total_failures`, `total_auth_failures`, `total_rate_limits`. Only `total_failures` (all providers, via `UpdateProviderStateAfterFailure`) and the LLM's request/token counters are actually written today.
- `provider_events` is an append-only audit log. `state_transition`, `cooldown_start` and `admin_notified` are written; `cooldown_end`, `test_call`, `test_success` and `test_failure` are declared but never emitted.

Live state is exposed by `GET /api/v1/provider-states`.

### Minimum viable llm.yaml

```yaml
providers:
  - name: "deepseek-primary"
    type: "openai"
    base_url: "https://api.deepseek.com/v1"
    api_key: "YOUR_DEEPSEEK_API_KEY"
    model: "deepseek-chat"
    max_tokens: 4096
    temperature: 0.1
    quality_score: 100
    enabled: true

execution:
  sequential: true
  max_concurrent: 1
  timeout_seconds: 60
  max_retries: 2
  fallback_below_quality_score: 60
  only_on_ambiguous: true
```

## Known gaps

- A top-level `deepseek:` block (rate limits, supported model list, `vision_support`, and so on) may appear in a local `llm.yaml`, but `llm.LLMConfig` parses only `providers:` and `execution:`. Extra keys are read by nothing today.
- `config.LLM` (`sequential`, `max_concurrent`, `timeout_seconds`, `max_retries`) and the whole `config.OpenCV` section are parsed but not consumed. The ffprobe tag cross-check stands in for the intended OpenCV frame check.
- `scanner.skip_unchanged`, `rescan.full_rescan_hours`, `rescan.detect_changes` and `rescan.state_file` are parsed but not enforced by the current code paths; change detection always uses the `scan_state` table. `rescan.state_file` / `storage.state_file` only affect the resolved path, which nothing writes to yet. Likewise `database.wal_mode` is unused because WAL is unconditional.
- `endpoint.max_concurrent_listings` **is** live (it bounds concurrent directory listings, default 8). What is not live on the endpoint block: `type` is informational, `port` is ignored in favour of the port in the `root` URL, and only `smb://` roots scan successfully — FTP/NFS/HTTPS/WebDAV remain future work.
- `assets.thumbnail_format` is parsed but unused: thumbnails are always written as `thumb_low_<id>.jpg` / `thumb_high_<id>.jpg` regardless of the value.
- `scanner.hash_algorithm` is parsed and defaulted to `sha256`, but nothing reads it: `computeFingerprint` always hashes with SHA-256.
- `database.max_open_connections` / `database.max_idle_connections` are parsed but unused; `db.Open` hardcodes a 4/4 pool.
- `logging.level`, `logging.format`, `logging.rotate_max_size_mb` and `logging.rotate_max_backups` are parsed but unused. Only `logging.output` has an effect — and only on the resolved path that `storage.logs_dir` is derived from, not on where records go (stderr).
- `tmdb.enable_omdb_fallback` is parsed and never read: the OMDB stage depends only on OMDB having a key, not on this flag.
- `provider_state.total_requests` and the token counters are written by the LLM client only, so metadata providers keep `total_requests = 0`; `total_rate_limits` is never incremented.
- The `external_providers` `id` must equal the provider's own manifest id, but only the provider knows that id, so the equality is enforced when the provider is loaded rather than by `validate()`.
- The `testing` provider state and the `cooldown_end` / `test_call` / `test_success` / `test_failure` event types are declared but never produced — the test-call path has no callers.
- Fanart.tv has no health reporting: `enrichArtwork` discards its errors, so a failing Fanart key never appears in `provider_state`.
- Watchmode and Trakt are integrated and issue valid requests (Watchmode resolves a TMDB id with `/v1/search/` then fetches `/v1/title/{id}/details/`; Trakt resolves it through `/search/tmdb/{id}?type=movie`). Simkl's contract is implemented but the configured key is Trakt's, so the live service rejects it with `client_id_failed`; it is registered disabled in the provider registry. Their config blocks are correct and need no change.
