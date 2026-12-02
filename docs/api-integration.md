# API Integration Documentation

## Overview

The movie catalog uses multiple external APIs for metadata enrichment, artwork acquisition, and streaming availability. All APIs support multi-key rotation for failover and rate-limit handling.

## Supported Providers

### 1. TMDB (The Movie Database) — Primary Metadata Source

**Purpose:** Canonical movie titles, posters, backdrops, cast, crew, genres, keywords, ratings, release dates, certifications, watch providers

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

**Endpoints Used:**
- `/3/search/movie` — Search by title + year
- `/3/movie/{id}` — Full movie details
- `/3/movie/{id}/credits` — Cast and crew
- `/3/movie/{id}/images` — Posters, backdrops, logos
- `/3/movie/{id}/alternative_titles` — Translations
- `/3/movie/{id}/watch/providers` — Streaming availability by country
- `/3/movie/{id}/release_dates` — Certifications

### 2. OMDB — Secondary Metadata Source

**Purpose:** IMDb ratings, Rotten Tomatoes scores, Metacritic scores, awards, box office

**API:** http://www.omdbapi.com/

**Config:**
```yaml
omdb:
  api_keys: ["KEY1", "KEY2", "KEY3"]  # Multi-key rotation
  api_key: "SINGLE_KEY"              # Deprecated, use api_keys
  base_url: "https://www.omdbapi.com/"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** 1,000 requests/day
**Authentication:** API Key

**Multi-Key Rotation:** Automatically rotates keys on 401/403/rate-limit errors

**Endpoints Used:**
- `?apikey=KEY&t=TITLE&y=YEAR&plot=full` — Search by title
- `?apikey=KEY&i=IMDB_ID&plot=full` — Search by IMDB ID

### 3. Fanart.tv — High-Quality Artwork

**Purpose:** HD logos, clearart, discart, banners, thumbs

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

**Endpoints Used:**
- `/movies/{tmdb_id}` — All artwork for movie

### 4. Watchmode — Streaming Availability

**Purpose:** Where to stream movies by country

**API:** https://api.watchmode.com/

**Config:**
```yaml
watchmode:
  api_key: "YOUR_WATCHMODE_API_KEY"
  base_url: "https://api.watchmode.com"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** 2,500 credits/month
**Authentication:** API Key

**Endpoints Used:**
- `/title/search?tmdb_id={id}` — Streaming sources by TMDB ID

### 5. Trakt.tv — Movie Metadata & Ratings

**Purpose:** Community ratings, watch tracking, alternative titles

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

**Endpoints Used:**
- `/movies/{trakt_id}` — Movie details
- `/movies/{slug}` — Movie details by slug

### 6. Simkl — Multi-Media Tracking

**Purpose:** Alternative metadata source, ratings, tracking

**API:** https://api.simkl.org/

**Config:**
```yaml
simkl:
  client_id: "YOUR_SIMKL_CLIENT_ID"
  client_secret: "YOUR_SIMKL_CLIENT_SECRET"
  base_url: "https://api.simkl.org"
  timeout_seconds: 15
  rate_limit_per_second: 1
```

**Free Tier:** Generous non-commercial
**Authentication:** Client ID + Client Secret

**Endpoints Used:**
- `/search/movies/{tmdb_id}` — Search by TMDB ID

## Enrichment Chain

The enrichment pipeline runs providers in order:

```
1. TMDB (primary) — Canonical metadata, posters, cast, crew
   └─ If TMDB fails or returns incomplete data →
2. OMDB (fallback) — IMDb/Rotten Tomatoes/Metacritic ratings
   └─ If still incomplete →
3. Watchmode (streaming) — Streaming providers by country
   └─ If still incomplete →
4. Trakt.tv (metadata) — Community ratings, alternative data
   └─ If still incomplete →
5. Simkl (multi-media) — Alternative metadata
   └─ If still incomplete →
6. LLM Disambiguation — Only for ambiguous filenames (<0.85 confidence)
```

## Artwork Acquisition

### Cover Resolution

All covers are downloaded at TMDB `original` size (typically 2000x3000+ pixels) suitable for 4k/8k backgrounds.

**Naming Convention:**
- `cover_{movie_id}.jpg` — Main poster at original resolution
- `backdrop_{movie_id}.jpg` — Backdrop at original resolution
- `logo_{movie_id}.png` — HD logo (transparent)
- `clearart_{movie_id}.png` — Character art (transparent)
- `discart_{movie_id}.png` — Disc art

### Multi-Source Cover Download

1. TMDB original poster
2. Fanart.tv movie poster
3. Web search (Bing/Google/DuckDuckGo) — fallback for missing covers

### Cover Validation

- Minimum dimensions: 1500px width for posters
- Minimum file size: 10KB
- Valid JPEG format (magic bytes check)
- Perceptual hash dedup

## API Key Rotation

All API clients support automatic key rotation on:
- HTTP 401 Unauthorized
- HTTP 403 Forbidden  
- Rate-limit errors

Configure multiple keys:
```yaml
omdb:
  api_keys: ["key1", "key2", "key3"]
watchmode:
  api_keys: ["key1", "key2"]
```

## Retry Logic

**SMB Dial/Mount:**
- Retry count: 3 (configurable via `retry_count`)
- Retry delay: 5 seconds (configurable via `retry_delay_seconds`)

**Cover Download:**
- Max retries: 3
- Backoff: 1s, 2s, 3s between attempts

**API Calls:**
- Token bucket rate limiter per provider
- Automatic key rotation on auth failures

## HTTP/3 REST API

### Server

**Framework:** Gin Gonic
**Protocol:** HTTP/3 (QUIC) with HTTP/2 fallback
**Compression:** Brotli
**Port:** 8080 (configurable via `CATALOG_API_ADDR`)

### Endpoints

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/health` | Health check |
| GET | `/api/v1/movies` | List movies (paginated) |
| GET | `/api/v1/movies/{id}` | Get full movie details |
| GET | `/api/v1/movies/{id}/versions` | Get all versions for a movie |
| GET | `/api/v1/versions/{id}` | Get version details |
| GET | `/api/v1/versions/{id}/streams` | Get video/audio/subtitle streams |
| GET | `/api/v1/search?q=QUERY` | Search movies |
| GET | `/api/v1/stats` | Catalogue statistics |
| GET | `/api/v1/covers/{movie_id}` | Get cover image |
| GET | `/api/v1/artwork/{movie_id}/{type}` | Get artwork (logo, clearart, discart) |
| POST | `/api/v1/movies/{id}/reprocess` | Trigger re-processing of individual movie |

### Response Format

All endpoints return JSON with consistent structure:
```json
{
  "data": { ... },
  "count": N,
  "limit": N,
  "offset": N
}
```

### Individual Movie Re-processing

To re-process a specific movie from clean slate:

```bash
curl -X POST http://localhost:8080/api/v1/movies/123/reprocess
```

This resets the enrichment status and processing status, allowing the scanner to re-process the movie on the next scan run.

## Validation Rules

All enriched movies must pass validation before being written:

| Field | Requirement |
|-------|-------------|
| canonical_title | Non-empty, >2 chars |
| year | 1888-current_year+2 |
| tmdb_id | >0 |
| imdb_id | Starts with "tt", >=7 chars |
| plot | >50 characters |
| language | ISO 639-1 (2 chars) |
| actors | >5 characters |
| score_imdb | 0-10 |
| score_rotten_tomatoes | 0-100 |
| poster_path | Must contain `image.tmdb.org/t/p/original` |
| local_poster_path | File must exist |

Versions must pass:
- quality_label: Not "Unknown"
- quality_score: >0
- video_codec: Non-empty
- audio_tracks: Valid JSON
- cover_path: File must exist

## Error Handling

All API clients implement:
1. Token bucket rate limiting
2. Multi-key rotation on auth failures
3. Retry with exponential backoff
4. Graceful degradation (skip provider if unavailable)
5. Structured error logging with context

## Rate Limits

| Provider | Free Tier | Rate Limit |
|----------|-----------|------------|
| TMDB | Unlimited | ~40 req/10s |
| OMDB | 1,000/day | ~1 req/s |
| Fanart.tv | Personal | ~1 req/s |
| Watchmode | 2,500 credits/month | ~1 req/s |
| Trakt | 200-1,000/hour | ~1 req/s |
| Simkl | Generous | ~1 req/s |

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