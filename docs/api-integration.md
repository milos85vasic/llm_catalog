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

**Behavior:** runs only after a validated TMDB result, only when `api_key` is non-empty, and only for movies with a `tmdb_id`. Banners and thumbs are not fetched.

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

**Behavior:** merged onto a validated TMDB result — fills streaming providers, and fills release date / runtime / rating only where those fields are still empty.

**Endpoints Used:**
- `/title/search?tmdb_id={id}` — streaming sources for a TMDB ID (`SearchByTMDBID`). Note this is the *search* endpoint, not `/title/{id}/details`.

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

**Behavior:** merged onto a validated TMDB result. A longer Trakt plot replaces the TMDB one; genres and cast fill only when empty.

**Endpoints Used:**
- `/movies/{id}` — Movie details by Trakt ID
- `/movies/{slug}` — Movie details by slug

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

**Behavior:** merged onto a validated TMDB result, filling rating, plot, genres and cast only where empty.

**Endpoints Used:**
- `/search/movies/{tmdb_id}` — Search by TMDB ID

## Enrichment Chain

`Enricher.Enrich` (`internal/metadata/enricher.go`) has three stages. Only stages 1→2→3 are fallbacks; Watchmode, Trakt, Simkl and Fanart.tv are additive merges performed *inside* a successful stage 1.

```text
Stage 1: TMDB search + details
  ├─ validateMovie passes?
  │   ├─ merge Watchmode  (streaming, release date, runtime, rating gaps)
  │   ├─ merge Trakt.tv   (rating, longer plot, genre/cast gaps)
  │   ├─ merge Simkl      (rating, plot, genre/cast gaps)
  │   ├─ merge Fanart.tv  (logo, clearart, discart URLs)
  │   └─ return movie
  └─ fails validation or errors → Stage 2

Stage 2: OMDB (by IMDb ID first, then title + year)
  └─ validates → return movie   (currently always the title+year branch — see Known gaps)

Stage 3: LLM disambiguation
  └─ only when parser confidence < scanner.metadata_confidence_threshold
     and stages 1–2 both failed

Fallback: fillMissingFields (TMDB details + credits) on any partial movie
```

Each provider is gated by `ProviderStateManager.IsProviderReady`, so a provider that is cooling down or `auth_failed` is skipped without an HTTP call.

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

Token counters are written by the LLM client only (`recordTokenUsage` per completion); the metadata/artwork clients move `total_requests` / failure counters but never tokens, since none of those APIs report usage.

**`provider_events`** — append-only audit log with `event_type` in `state_transition`, `cooldown_start`, `cooldown_end`, `test_call`, `test_success`, `test_failure`, `admin_notified`, plus `old_state`, `new_state`, `error_code`, `error_message`, `cooldown_seconds`, `retry_count` and `created_at`.

Cooldown math: `base << (consecutive_failures - 1)`, capped at 300 s. Base is 1 s for every metadata provider and `deepseek`, 5 s for `llm`. `auth_failed` auto-resets after 24 hours.

Live view: `GET /api/v1/provider-states`.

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

### Response Shapes

There is no generic `data` envelope. Each handler returns its own keys:

- List: `{"movies": [...], "count": N, "limit": N, "offset": N}`
- Search: `{"query": "...", "movies": [...], "count": N}`
- Movie detail: the movie object itself, including `versions: [...]`
- Versions: `{"versions": [...], "count": N}`
- Streams: `{"streams": [...], "count": N}`
- Stats: a flat object with `movie_count`, `version_count`, `complete_movies`, `incomplete_movies`, `complete_versions`, `incomplete_versions`, `missing_covers`, `missing_posters`, `api_keys_configured`
- Provider states: a JSON array of `{provider_name, state, cooldown_until, consecutive_failures, last_error_code, last_error_message, last_success_at, last_failure_at, retry_count}`
- Errors: `{"error": "message"}` with 400/404/500

`VersionInfo` fields: `id`, `movie_id`, `endpoint_id`, `directory_path`, `file_path`, `remote_url`, `quality`, `quality_label`, `quality_score`, `subtitle_languages`, `cover_path`, `thumbnail_low_path`, `thumbnail_high_path`, `frame_paths`, `video_codec`, `video_profile`, `video_bitrate`, `video_framerate`, `video_resolution`, `video_hdr`, `container_format`, `overall_bitrate`, `duration_seconds`, `fingerprint`, `processing_status`, `analyzed_at`.

`StreamInfo` fields match the `video_streams` columns plus `stream_type`, excluding `tags`.

`stats.api_keys_configured` is currently hardcoded to `4` rather than counted from config.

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

`Enricher.validateMovie` gates the enriched movie. Every check must pass:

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

## Known gaps

- `stats.api_keys_configured` is a hardcoded constant (`4`), not a count of configured credentials.
- Watchmode, Fanart.tv, Trakt and Simkl expose a single credential each; the multi-key rotation described in older revisions of this document applies to OMDB only.
- Fanart.tv URLs are stored on the `movies` row (`logo_path`, `clearart_path`, `discart_path`) but the images are not downloaded to `assets/`; `/api/v1/artwork/{movie_id}/{type}` serves the file path if one exists on disk.
- The API has no write surface other than `POST /api/v1/movies/{id}/reprocess`; there is no trigger-scan endpoint, so scanning remains a CLI operation. The reprocess handler also 404s on an unknown `id` rather than queueing nothing.
- **Trakt merge is effectively unreachable in practice.** `Enricher.Enrich` passes `m.TMDBID` into `TraktClient.GetMovie`, but that method requests `/movies/{id}`, which Trakt resolves as a *Trakt* ID. Unless a Trakt ID happens to equal the TMDB ID the call 404s and the merge is skipped. This needs a code fix (look up by `trakt_id`/slug first); the docs describe the intended chain, not today's success rate.
- **The OMDB IMDb-ID lookup path never fires.** In `Enrich` the TMDB result is assigned inside the `if tmdbReady` block (`m, err := ...`), so the outer movie is still nil when stage 2 runs; `enrichWithOMDB` therefore always takes the title + year branch. Also a code fix, not a documentation gap.
