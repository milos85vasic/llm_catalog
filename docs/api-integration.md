# API Integration

## TMDB (The Movie Database) — Primary

TMDB is free and provides IMDB-alternative scores, posters, cast, plot, release dates, and languages.

### Authentication
Two methods supported (both in `config.yaml`):
- **API Key v3** — `api_key` query parameter
- **Read Access Token** — Bearer token in `Authorization` header

### Endpoints Used

| Endpoint | Purpose |
|----------|---------|
| `/search/movie` | Search by title/year to find TMDB ID |
| `/movie/{id}` | Full movie details (title, year, plot, runtime, language, release date) |
| `/movie/{id}/credits` | Cast (actors) |
| `/movie/{id}/external_ids` | IMDB ID, etc. |
| `/movie/{id}/images` | Poster/backdrop paths |
| `/trending/movie/week` | Optional popularity hints |

### Data Mapped to DB

| TMDB Field | DB Column |
|------------|-----------|
| title | movies.canonical_title |
| release_date | movies.year |
| overview | movies.plot |
| original_language | movies.language |
| vote_average | movies.score_imdb (10-point scale) |
| credits.cast | movies.actors |
| external_ids.imdb_id | movies.imdb_id |
| poster_path | assets.cover |
| backdrop_path | assets.cover (fallback) |

### Rate Limiting
Free tier: ~40 requests per 10 seconds. Configured via `tmdb.rate_limit_per_second` (default 4/s to stay safe).

## OMDB — Secondary Fallback

Used when TMDB fails or is unavailable.

| Endpoint | Purpose |
|----------|---------|
| `/?apikey=...&t={title}&y={year}` | Movie details by title + year |
| `/?apikey=...&i={imdb_id}` | Movie details by IMDB ID |

### Data Mapped

| OMDB Field | DB Column |
|------------|-----------|
| Title | movies.canonical_title |
| Year | movies.year |
| Plot | movies.plot |
| Actors | movies.actors |
| imdbRating | movies.score_imdb |
| Ratings[Rotten Tomatoes] | movies.score_rotten_tomatoes |
| Language | movies.language |
| Poster | assets.cover |

### Rate Limiting
Free tier: 1,000 requests/day. Configured via `omdb.rate_limit_per_second` (default 1/s).

## Error Handling

- API failures are logged to `scan_logs`.
- On TMDB failure, falls back to OMDB (if enabled).
- On OMDB failure, movie is recorded with available metadata; LLM may be invoked for ambiguous content.
- Transient errors retry up to `max_retries` times with exponential backoff.
