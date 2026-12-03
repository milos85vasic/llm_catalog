# API Integration Documentation

## Overview

The movie catalog uses multiple external APIs for metadata enrichment, artwork acquisition, and streaming availability. Providers are health-tracked in the `provider_state` table and audited in `provider_events`; a provider in cooldown or `auth_failed` is skipped rather than retried.

## Supported Providers

### 1. TMDB (The Movie Database) — Primary Metadata Source

**Purpose:** Canonical movie titles, posters, backdrops, cast, crew, genres, keywords, ratings

**API:** https://developer.themoviedb.org/docs

**Config:**
```yaml
tmdb:
  api_key: "YOUR_TMDB_API_KEY"
  api_read_access_token: "YOUR_TMDB_READ_ACCESS_TOKEN"
  base_url: "https://api.themoviedb.org/3"
  image_base_url: "https://image.tmdb.org/t/p"
  timeout_seconds: 15
  rate_limit_per_second: 4
  enable_omdb_fallback: true
```

**Free Tier:** Unlimited requests (~40 req/10s)
**Authentication:** API Key or Bearer Token

**Endpoints Used** (these are the four actually called plus search):
- `/search/movie` — Search by title + year
- `/movie/{id}` — Full movie details
- `/movie/{id}/credits` — Cast and crew
- `/movie/{id}/alternative_titles` — Translations
- `/movie/{id}/images` — Posters, backdrops, logos

There are no client methods for TMDB `watch/providers` or `release_dates`; streaming availability comes from Watchmode.

### 2. OMDB — Fallback Metadata Source

**Purpose:** IMDb ratings, Rotten Tomatoes scores, Metacritic scores, awards, box office

**API:** http://www.omdbapi.com/

**Config:**
```yaml
omdb:
  api_keys: ["YOUR_OMDB_KEY_1", "YOUR_OMDB_KEY_2"]  # multi-key rotation
  api_key: "YOUR_OMDB_KEY"                          # deprecated, used only when api_keys is empty
  base_url: "https://www.omdbapi.com/"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** 1,000 requests/day
**Authentication:** API Key

**Multi-Key Rotation:** OMDB is the only provider that accepts multiple keys. A client holds `api_keys` and rotates the index on every attempt; a lookup makes at most `len(api_keys)` attempts and rotates on 401/403/rate-limit errors.

**Endpoints Used:**
- `?apikey=KEY&t=TITLE&y=YEAR&plot=full` — Search by title
- `?apikey=KEY&i=IMDB_ID&plot=full` — Search by IMDB ID

### 3. Fanart.tv — High-Quality Artwork

**Purpose:** HD logos, clearart, discart

**API:** https://webservice.fanart.tv/v3

**Config:**
```yaml
fanart_tv:
  api_key: "YOUR_FANART_TV_API_KEY"
  base_url: "https://webservice.fanart.tv/v3"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** Personal use (generous)
**Authentication:** API Key

**Behavior:** runs only after an accepted TMDB result, only when `api_key` is non-empty, and only for movies with a `tmdb_id`. Banners and thumbs are not fetched. Failures are swallowed — `enrichArtwork` never records provider state, so Fanart.tv health does not appear in `provider_state`.

**Endpoints Used:**
- `/movies/{tmdb_id}` — All artwork for movie

### 4. Watchmode — Streaming Availability

**Purpose:** Where to stream movies by country

**API:** https://api.watchmode.com/

**Config:**
```yaml
watchmode:
  api_key: "YOUR_WATCHMODE_API_KEY"   # single key only
  base_url: "https://api.watchmode.com"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** 2,500 credits/month
**Authentication:** API Key

**Behavior:** merged onto an accepted TMDB result — fills streaming providers, and fills release date / runtime / rating only where those fields are still empty. **Producing data:** the two-call contract below issues valid requests and Watchmode contributed streaming availability at the last live scan.

**Endpoints Used:**
- `GET /v1/search/?search_field=tmdb_movie_id&types=movie` — resolve the Watchmode id (a TMDB id is not a Watchmode id)
- `GET /v1/title/{id}/details/` — the movie record

`base_url` may be given with or without the `/v1` suffix; it is normalised. A search with no title results is a healthy no-match (`nil, nil`), not an error.

### 5. Trakt.tv — Movie Metadata & Ratings

**Purpose:** Community ratings, plot, genres, cast

**API:** https://trakt.docs.apiary.io/

**Config:**
```yaml
trakt:
  client_id: "YOUR_TRAKT_CLIENT_ID"
  client_secret: "YOUR_TRAKT_CLIENT_SECRET"
  base_url: "https://api.trakt.tv"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** 200-1,000 requests/hour
**Authentication:** Client ID

**Behavior:** merged onto an accepted TMDB result. A longer Trakt plot replaces the TMDB one; genres and cast fill only when empty. **Producing data:** the id-resolution call below issues a valid request and Trakt contributed fields at the last live scan.

**Endpoints Used:**
- `GET /search/tmdb/{tmdb_id}?type=movie&extended=full` — resolve a TMDB id to the Trakt movie record. `/movies/{id}` is Trakt's *own* id namespace; handing it a TMDB id 404s for most titles and returns a different movie when the numbers happen to collide.
- Headers `trakt-api-key` (the client id) and `trakt-api-version: 2` are required on every call.

### 6. Simkl — Multi-Media Tracking

**Purpose:** Alternative metadata source, ratings

**API:** https://api.simkl.com/

**Config:**
```yaml
simkl:
  client_id: "YOUR_SIMKL_CLIENT_ID"
  client_secret: "YOUR_SIMKL_CLIENT_SECRET"
  base_url: "https://api.simkl.com"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** Generous non-commercial
**Authentication:** Client ID + Client Secret

**Behavior:** merged onto an accepted TMDB result, filling rating, plot, genres and cast only where empty. **Not producing data today:** the live service rejects the configured client id with `{"error":"client_id_failed"}`, because that value is Trakt's key. The code path is complete and tested against a local fixture; what is missing is a Simkl application key. See [providers/simkl.md](providers/simkl.md).

**Endpoints Used:**
- `GET /redirect?to=simkl&tmdb={id}&type=movie` — resolve a TMDB id to a Simkl id (the id is read from the `Location` path; the redirect is not followed)
- `GET /movies/{simkl_id}?extended=full` — the movie record

## Enrichment Chain

`Enricher.Enrich` (`internal/metadata/enricher.go`) has three stages. Only stages 1→2→3 are fallbacks; Watchmode, Trakt, Simkl and Fanart.tv are additive merges performed *inside* a successful stage 1.

```text
Stage 1: TMDB search + details
  ├─ errors, or no match (not-found) → Stage 2
  ├─ acceptMovie fails → Stage 2
  └─ acceptMovie passes
      ├─ merge Watchmode  (streaming, release date, runtime, rating gaps)
      ├─ merge Trakt.tv   (rating, longer plot, genre/cast gaps)
      ├─ merge Simkl      (rating, plot, genre/cast gaps)
      ├─ merge Fanart.tv  (logo, clearart, discart URLs)
      ├─ validateMovie → enrichment_status = 'complete'
      └─ otherwise     → enrichment_status = 'partial'
      return movie

Stage 2: OMDB (by IMDb ID first, then title + year)
  └─ acceptMovie → return movie   (currently always the title+year branch — see Known gaps)

Stage 3: LLM disambiguation
  └─ only when parser confidence < scanner.metadata_confidence_threshold
     and stages 1–2 both failed; the LLM's title is then resolved through TMDB

Fallback: fillMissingFields (TMDB details + credits) on any partial movie
```

Each provider is gated by `ProviderStateManager.IsProviderReady`, so a provider that is cooling down or `auth_failed` is skipped without an HTTP call.

### Acceptance vs completeness

`acceptMovie` and `validateMovie` answer different questions:

- **`acceptMovie` decides whether the result is written.** A real title (>= 2 chars), a plausible year (1888 – current+2), a plot (>= 10 chars) and at least one external identifier (a TMDB id **or** an IMDb `tt` id) is enough. This is what makes the OMDB fallback rung reachable at all: no non-TMDB provider can supply a TMDB id, an original-size TMDB poster, cast, genres *and* runtime, so using the strict field set as the acceptance gate silently discarded every fallback result — the opposite of what a fallback chain is for.
- **`validateMovie` decides `complete` vs `partial`.** It demands the full TMDB field set. Failing it no longer rejects the row; `finaliseAcceptance` labels it `partial`, never silently `complete`.

### "No match" is not a provider failure

`errNotFound` separates "the provider answered correctly and has no match" from a real fault. All three stages record **success** for a not-found answer and only record a **failure** for a genuine fault:

| Stage | Not-found (recorded as success) | Genuine fault (recorded as failure) |
| --- | --- | --- |
| TMDB | zero results, or results that cannot be disambiguated | transport, HTTP status, decode errors |
| OMDB | `Movie not found!`, `Incorrect IMDb ID.` | `Invalid API key!`, `Request limit reached!`, other `Response="False"` payloads |
| LLM | the LLM answered, but TMDB has no record of the title it named | the LLM call itself failed |

Provider health is attributed to the provider that actually faulted: the TMDB miss inside stage 3 is an LLM *success*, because the LLM answered correctly.

## Provider Health and Audit Tables

Two tables back the health model, created by `db.ProviderStateManager.EnsureTables`:

**`provider_state`** — one row per provider (`tmdb`, `omdb`, `fanarttv`, `watchmode`, `trakt`, `simkl`, `llm`, `deepseek`):

| Column | Meaning |
| --- | --- |
| `provider_name` | Primary key |
| `state` | `healthy` \| `cooling_down` \| `testing` \| `auth_failed` |
| `cooldown_until` | Timestamp before which the provider is skipped |
| `consecutive_failures` | Drives exponential backoff |
| `last_error_code`, `last_error_message` | Most recent failure |
| `last_success_at`, `last_failure_at`, `admin_notified_at` | Timestamps |
| `retry_count` | Retry attempts recorded |
| `total_requests`, `total_tokens`, `total_prompt_tokens`, `total_completion_tokens` | Cumulative usage |
| `total_failures`, `total_auth_failures`, `total_rate_limits` | Cumulative failure classes |

The LLM client is the **only** writer of `total_requests` and the three token counters (`recordTokenUsage` per completion). The metadata/artwork clients never touch them, so a metadata provider's `total_requests` stays `0` no matter how many lookups it served. `total_failures` (and `total_auth_failures` on the terminal path) are written for every provider by `UpdateProviderStateAfterFailure`. `total_rate_limits` is never incremented by any code path.

**`provider_events`** — append-only audit log with `event_type` in `state_transition`, `cooldown_start`, `cooldown_end`, `test_call`, `test_success`, `test_failure`, `admin_notified`, plus `old_state`, `new_state`, `error_code`, `error_message`, `cooldown_seconds`, `retry_count` and `created_at`. Only `state_transition`, `cooldown_start` and `admin_notified` are actually written today; the rest are declared and never emitted.

### What each state means for a scan

| State | Effect |
| --- | --- |
| `healthy` | Called normally. Set by a successful call *and* by a not-found answer |
| `cooling_down` | Skipped without an HTTP call until `cooldown_until` (transient fault, exponential backoff) |
| `testing` | Declared and tolerated by consumers; never entered today (the test-call helpers have no callers) |
| `auth_failed` | Skipped for 24 h, then auto-reset by `IsProviderReady` and retried |

Cooldown math:

- **Transient fault:** `base << (consecutive_failures - 1)`, capped at 300 s. Base is 1 s for every metadata provider and `deepseek`, 5 s for `llm`.
- **Terminal fault — `400`, `401`, `403`, `404`, `412`, `422`:** these are configuration/contract faults that cannot heal mid-scan, so they take the same 24 h cooldown as a credential failure instead of an exponential backoff that keeps retrying a broken endpoint. `auth_failed` auto-resets after 24 hours.
- **Not found:** not a failure at all — recorded as success, so an obscure title cannot cool a healthy provider down (see the not-found table above).

Counter reality: `total_requests` together with the three token counters is written by the LLM client only (`recordTokenUsage`); the metadata clients never touch them, so a metadata provider's `total_requests` stays `0`. `total_failures` and `total_auth_failures` are written for every provider by `UpdateProviderStateAfterFailure`. `total_rate_limits` is never incremented by any code path.

Live view: `GET /api/v1/provider-states` (per-provider state, cooldown and last error — not the cumulative counters).

## Artwork Acquisition

### Cover Resolution

All covers are downloaded at TMDB `original` size (typically 2000x3000+ pixels) suitable for 4k/8k backgrounds.

**Naming Convention:**
- `cover_{movie_id}.jpg` — Main poster at original resolution
- `backdrop_{movie_id}.jpg` — Backdrop at original resolution
- `logo_{movie_id}.png` — HD logo (transparent)
- `clearart_{movie_id}.png` — Character art (transparent)
- `discart_{movie_id}.png` — Disc art

### Cover Download & Validation

`assets.CoverDownloader.DownloadCover` makes up to **3 attempts** with a 1 s, 2 s, 3 s sleep between them, then validates the file:

- File size >= 1024 bytes
- First bytes are `FF D8 FF` (JPEG magic)

Anything else is deleted and the download is reported as failed. There is **no** minimum pixel dimension check and no perceptual-hash dedup.

An existing local cover is reused without re-downloading when it passes the same validation (>= 1 KB **and** JPEG magic bytes) — not on size alone. That is what makes rescans cheap without handing a corrupt leftover back to the caller.

### Multi-Source Cover Download

`DownloadFromMultipleSources` walks a caller-supplied list of URLs in order and returns the first that validates. It does not search the web: no Bing/Google/DuckDuckGo fallback exists.

## API Key Rotation

Only OMDB rotates keys. Configure several:
```yaml
omdb:
  api_keys: ["YOUR_OMDB_KEY_1", "YOUR_OMDB_KEY_2", "YOUR_OMDB_KEY_3"]
```

Every other provider takes one credential; there is no `api_keys` list for Watchmode, Fanart.tv, TMDB, Trakt or Simkl.

## Retry Logic

**SMB Dial/Mount:**
- Retry count: 3 (configurable per endpoint via `retry_count`)
- Retry delay: 5 s fixed (configurable per endpoint via `retry_delay_seconds`)

**Cover Download:**
- Max attempts: 3
- Backoff: 1 s, 2 s, 3 s between attempts

**API Calls:**
- Token-bucket rate limiter per provider (`rate_limit_per_second`)
- OMDB key rotation on auth failures
- Provider cooldown + exponential backoff through `provider_state`

## HTTP REST API

### Server

**Framework:** Gin Gonic
**Protocol:** HTTP/2 in cleartext via `h2c` (the code comment notes that production HTTP/3 would need quic-go plus TLS)
**Compression:** none configured
**Port:** 8080, overridable with the `CATALOG_API_ADDR` environment variable

The canonical server is `cmd/api-gin`. A second, legacy `net/http` server (`cmd/api`) exposes `/api/movies`, `/api/movies/{id}`, `/api/search`, `/api/versions/{id}`, `/api/covers/{version_id}`, `/api/thumbnails/{version_id}/{size}` and `/health` with on-demand image resizing. Both read `CATALOG_API_ADDR` and default to `:8080`, so only one can run at a time.

### The contract is the source of truth

[`api/openapi.yaml`](../api/openapi.yaml) is a machine-readable OpenAPI 3.1 description of every
endpoint, including the error shapes. It is not a document written alongside the code: it is
checked against the router and against live responses on every CI run (`internal/apicontract`), so
a route that exists in one and not the other fails the build, and a response that disagrees with
its schema fails too.

Treat the contract as authoritative when generating a client. The tables below are orientation for
a human reader; if one ever disagrees with the contract, the contract is right and the table is a
bug.

### Endpoints (`cmd/api-gin`)

| Method | Endpoint | Query parameters | Description |
| --- | --- | --- | --- |
| GET | `/health` | — | `{"status":"ok"}` |
| GET | `/api/v1/movies` | `limit` (default 50), `offset` (default 0) | Paginated movie list |
| GET | `/api/v1/movies/{id}` | — | Full movie detail with versions |
| GET | `/api/v1/movies/{id}/versions` | — | All versions for a movie |
| GET | `/api/v1/versions/{id}` | — | Single version |
| GET | `/api/v1/versions/{id}/streams` | — | Per-track rows from `video_streams` |
| GET | `/api/v1/search` | `q` (required), `limit` (default 20) | LIKE search over title and plot |
| GET | `/api/v1/stats` | — | Catalogue statistics |
| GET | `/api/v1/provider-states` | — | Provider health array |
| GET | `/api/v1/covers/{movie_id}` | — | Serves the first non-empty version cover for the movie |
| GET | `/api/v1/artwork/{movie_id}/{type}` | — | `type` must be `logo`, `clearart` or `discart` |
| POST | `/api/v1/movies/{id}/reprocess` | — | Reset processing/enrichment state |
| GET | `/api/v1/providers` | — | Every registered provider, enabled or not, ordered by priority then id |
| GET | `/api/v1/providers/{id}` | — | One provider; an unknown id is a 404 |
| PATCH | `/api/v1/providers/{id}` | — | JSON body with `enabled` and/or `priority`; persisted before the in-memory change |

### Response Shapes

There is no generic `data` envelope. Each handler returns its own keys:

- List: `{"movies": [...], "count": N, "limit": N, "offset": N}`
- Search: `{"query": "...", "movies": [...], "count": N}`
- Movie detail: the movie object itself, including `versions: [...]`
- Versions: `{"versions": [...], "count": N}`
- Streams: `{"streams": [...], "count": N}`
- Stats: a flat object with `movie_count`, `version_count`, `complete_movies`, `incomplete_movies`, `complete_versions`, `incomplete_versions`, `missing_covers`, `missing_posters`, `api_keys_configured`
- Provider states: a JSON array of `{provider_name, state, cooldown_until, consecutive_failures, last_error_code, last_error_message, last_success_at, last_failure_at, retry_count}`
- Providers: `{"providers":[{id, name, version, kind, capabilities, enabled, priority, source, health:{state, reason, retry_after}}]}`, ordered by priority then id; a single provider is the same object without the envelope
- Errors: `{"error": "message"}` with 400/404/500

`VersionInfo` fields: `id`, `movie_id`, `endpoint_id`, `directory_path`, `file_path`, `remote_url`, `quality`, `quality_label`, `quality_score`, `subtitle_languages`, `cover_path`, `thumbnail_low_path`, `thumbnail_high_path`, `frame_paths`, `video_codec`, `video_profile`, `video_bitrate`, `video_framerate`, `video_resolution`, `video_hdr`, `container_format`, `overall_bitrate`, `duration_seconds`, `fingerprint`, `processing_status`, `analyzed_at`.

`StreamInfo` fields match the `video_streams` columns plus `stream_type`, excluding `tags`.

`stats.api_keys_configured` is currently hardcoded to `4` rather than counted from config.

### Provider inspection and configuration

These endpoints are additive: `/health` and `/api/v1/provider-states` keep their shapes. A `PATCH` accepts `{"enabled":true}`, `{"priority":5}` or both; an empty body, or a body with neither field, is a `400` rather than a silent no-op. A write that cannot be persisted returns 500 and leaves the running configuration untouched. `health.reason` is never empty for an unusable provider: it either carries the provider's own explanation or restates the state with the action that clears it.

`enabled` is the operator switch and `health` is the provider's own report — a disabled provider with rejected credentials shows both. Providers are declared in `pkg/provider` and registered by `internal/providers.DefaultRegistry`; selection is by capability, ordered by priority ascending then id ascending. See [providers/architecture.md](providers/architecture.md).

**Wiring:** `cmd/api-gin` builds the registry with `provider.NewRegistry(db.NewProviderSettingsStore(database))`, registers the seven built-ins through `providerruntime.RegisterDefaults`, then calls `Load` before serving — so `GET /api/v1/providers` lists them all, including the disabled ones. `cmd/catalog` builds the same registry for a scan and installs `enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))`, so `PATCH /api/v1/providers/{id}` and `./catalog-scan providers disable <id>` change what the next enriched movie does, with no restart. Enablement is what crosses over: the enricher's stage order is still hard-coded.

### Individual Movie Re-processing

```bash
curl -X POST http://localhost:8080/api/v1/movies/123/reprocess
```

The handler sets every version of the movie to `processing_status = 'pending'` with `analyzed_at = ''`, and the movie to `enrichment_status = 'pending'` with `last_enriched_at = ''`. It returns:

```json
{
  "movie_id": 123,
  "status": "reprocessing_queued",
  "versions_reset": 2,
  "message": "Movie queued for re-processing. Run catalog-scan scan to process."
}
```

It does **not** itself re-scan or re-analyse anything — you must run `./catalog-scan scan` afterwards.

## Validation Rules

Two gates in `internal/metadata/enricher.go`. `acceptMovie` decides whether a result may be written at all; failing it moves down the fallback chain:

| Field | Requirement |
| --- | --- |
| canonical_title | Length >= 2 |
| year | 1888 – current_year+2 |
| external identifier | A TMDB id > 0 **or** an IMDb id starting `tt` with length >= 7 |
| plot | Length >= 10 |

`validateMovie` then decides `complete` vs `partial` (`finaliseAcceptance`). Failing it labels the row `partial` instead of rejecting it. Every check must pass for `complete`:

| Field | Requirement |
| --- | --- |
| canonical_title | Length >= 2 |
| year | 1888 – current_year+2 |
| tmdb_id | >0 |
| imdb_id | Starts with `tt`, length >= 7 |
| plot | Length >= 10 |
| language | Exactly 2 characters |
| actors or cast | At least one non-empty |
| genres | At least one entry |
| cast | At least one entry |
| runtime | >0 |
| poster_path | Must contain `image.tmdb.org/t/p/original` |

Score ranges and local file existence are not validated.

## Error Handling

All API clients implement:
1. Token-bucket rate limiting
2. OMDB multi-key rotation on auth failures
3. Retry with fixed backoff for cover downloads
4. Provider cooldown with exponential backoff, persisted across runs
5. Graceful degradation (skip provider if cooling down or unavailable)
6. Structured error logging with context

## Rate Limits

| Provider | Free Tier | Default rate limit |
| --- | --- | --- |
| TMDB | Unlimited | 4 req/s (config) |
| OMDB | 1,000/day | 1 req/s (config) |
| Fanart.tv | Personal | 1 req/s (config) |
| Watchmode | 2,500 credits/month | 1 req/s (config) |
| Trakt | 200-1,000/hour | 1 req/s (config) |
| Simkl | Generous | 1 req/s (config) |

## Configuration Files

- `config.yaml` — Runtime config (git-ignored, contains credentials)
- `config.yaml.example` — Example template (committed)
- `llm.yaml` — LLM provider chain (git-ignored)
- `llm.yaml.example` — LLM template (committed)

## Testing

Run the full test suite:
```bash
go test ./...
```

Run specific package tests:
```bash
go test ./internal/metadata/... -v
go test ./internal/parser/... -v
go test ./internal/analyzer/... -v
```

## Troubleshooting

**TMDB 401:** Check API key and read access token in `config.yaml`
**OMDB 401:** Verify API key(s) in `config.yaml`
**Fanart.tv 401:** Verify API key in `config.yaml`
**Cover download fails:** Check network connectivity and TMDB poster path
**API rate limited:** Reduce `rate_limit_per_second` in config
**Everything skipped:** `GET /api/v1/provider-states` and check `state` / `cooldown_until` — an `auth_failed` provider stays out of rotation for 24 hours
**Provider stuck in `auth_failed` after a config fix:** a `400`/`404`/`412`/`422` is treated as a terminal contract fault, exactly like a `401`/`403`. Fixing the request or the key does not shorten the 24 h window; wait it out or clear the row

## Known gaps

- `stats.api_keys_configured` is a hardcoded constant (`4`), not a count of configured credentials.
- **Trakt and Watchmode contribute; Simkl is blocked on a credential.** Both fixed integrations issued valid requests at the last live scan (Trakt resolves the TMDB id through `/search/tmdb/{id}`, Watchmode does a two-call search-then-details lookup). Simkl needs a real application key — the live service answers `{"error":"client_id_failed"}` for the configured one. Fanart.tv never records provider state, so its health is invisible in `provider_state`.
- **The registry governs enablement, not order.** `Enricher.Enrich` consults a `ProviderEnabledFunc` installed by `cmd/catalog`, so a disabled provider is skipped before its HTTP call. Stage order and the additive merge order are still written into the code, not read from `provider.Registry.ByCapability`.
- **External providers load from configuration, but a scan does not call them.** `external_providers` names each socket; `internal/providerruntime.RegisterExternal` dials it, validates the manifest and registers it with `source: "external"` in the same registry as the built-ins, so it appears in `GET /api/v1/providers` and can be exercised with `catalog providers probe <id>`. A provider that cannot be loaded is listed with `health.state: "unavailable"` and a reason naming the socket; a duplicate id fails startup. Enrichment itself still runs the hard-coded stages in `internal/metadata`, so an external provider's results are not merged and are not gated by `acceptMovie`.
- `provider_events` only ever receives `state_transition`, `cooldown_start` and `admin_notified`; `cooldown_end`, `test_call`, `test_success` and `test_failure` are declared but never emitted, and no code enters the `testing` state.
- `provider_state.total_requests` and the token counters are written by the LLM client only; metadata providers keep `total_requests = 0`. `total_rate_limits` is never incremented.
- `tmdb.enable_omdb_fallback` is parsed but never read: stage 2 runs whenever OMDB has a key configured.
- A genuine TMDB transport error raised inside stage 3 is still recorded against the `llm` provider; only a TMDB *miss* is correctly attributed as an LLM success.
- Watchmode, Fanart.tv, Trakt and Simkl expose a single credential each; the multi-key rotation described in older revisions of this document applies to OMDB only.
- Fanart.tv URLs are stored on the `movies` row (`logo_path`, `clearart_path`, `discart_path`) but the images are not downloaded to `assets/`; `/api/v1/artwork/{movie_id}/{type}` serves the file path if one exists on disk.
- The API has no write surface other than `POST /api/v1/movies/{id}/reprocess`; there is no trigger-scan endpoint, so scanning remains a CLI operation. The reprocess handler also 404s on an unknown `id` rather than queueing nothing.
- **The Trakt merge was unreachable and now resolves ids.** `Enricher.Enrich` passes `m.TMDBID` into `TraktClient.GetMovie`, which used to hit `/movies/{id}` — Trakt's *own* id namespace — and 404 for most titles. It now resolves through `/search/tmdb/{id}?type=movie&extended=full` with the required `trakt-api-key` / `trakt-api-version` headers, and Watchmode's request shape was corrected the same way (see the sections above).
- **The OMDB IMDb-ID lookup path never fires.** In `Enrich` the TMDB result is assigned inside the `if tmdbReady` block (`m, err := ...`), so the outer movie is still nil when stage 2 runs; `enrichWithOMDB` therefore always takes the title + year branch. Also a code fix, not a documentation gap.
