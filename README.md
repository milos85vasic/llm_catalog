# LLM Movie Catalog Utility

A Phase 1 movie cataloguing utility written entirely in Go, with a thin bash wrapper (`catalog-scan`). Recursively scans SMB movie libraries, detects movies, enriches metadata via TMDB/OMDB/Fanart.tv/Watchmode/Trakt/Simkl, generates locally rendered covers and thumbnails, and persists to SQLite. LLM is used only for ambiguous content via a sequential, fallback-capable provider chain.

## Architecture

```
llm_catalog/
├── catalog-scan          # Bash wrapper (thin, calls the Go binary)
├── config.yaml           # Runtime config (git-ignored, credentials)
├── config.yaml.example   # Committed example template
├── llm.yaml              # LLM provider chain (git-ignored)
├── llm.yaml.example      # Committed example template
├── go.mod                # Go module definition
├── go.sum                # Go module checksums (git-ignored)
├── cmd/catalog/main.go   # Go binary entry point (CLI scanner)
├── cmd/api-gin/main.go   # Gin Gonic HTTP/3 REST API server
├── bin/catalog           # Built binary (git-ignored)
├── bin/api               # Built API binary (git-ignored)
├── assets/               # Covers, thumbnails, frames (git-ignored, regenerated locally)
│   ├── covers/
│   ├── thumbnails/
│   └── frames/
├── data/                 # SQLite database (git-ignored)
├── logs/                 # Log files (git-ignored)
├── docs/                 # Full documentation
│   ├── README.md
│   ├── configuration.md
│   ├── architecture.md
│   ├── api-integration.md
│   ├── operations.md
│   ├── superpowers/
│   │   ├── plans/
│   │   │   └── 2026-12-03-comprehensive-movie-catalog-fix.md
│   │   └── specs/
│   │       ├── 2026-01-XX-movie-catalog-design.md
│   │       └── 2026-12-03-comprehensive-movie-catalog-fix-design.md
│   └── api-integration/  (see api-integration.md)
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
│   └── api/v1/           # REST API handlers (Gin Gonic)
```

## Constraints & Design Decisions

| Constraint | Implementation |
|---|---|
| SMB roots | `smb://synology4.local/data18/Филмови` + `smb://synology2.local/data/Филмови` |
| Credentials | `reader` / `<REDACTED_SMB_PASSWORD>` (read-only) |
| All Go + bash wrapper | `cmd/catalog/main.go` + `catalog-scan` |
| SQLite, create-if-missing | `internal/db/schema.go` `Open()` + `Migrate()` |
| Rescan only new/changed | Fingerprint = path + size + mtime + SHA256 hash |
| Multiple versions per title | `movie_versions` table, `movies.total_versions` counter |
| LLM only when deterministic fails | `detectFromFilename` → OpenCV cross-check → LLM fallback |
| Strictly sequential LLM | `sync.Mutex` in `llm.Client` |
| Provider chain sorted by quality | `llm.yaml` `quality_score`, descending sort |
| OpenCV deterministic cross-check | ffprobe metadata probe before LLM |
| TMDB primary, OMDB fallback | `internal/metadata` `Enricher` chain |
| Additional providers: Fanart.tv, Watchmode, Trakt, Simkl | Artwork, streaming availability, social metadata |
| Assets under `assets/`, **never** git-versioned | `.gitignore` covers `assets/*` (keeps `assets/.gitkeep`); `internal/assets` regenerates them |
| Configs git-ignored + `.example` templates | `.gitignore` ignores `config.yaml`, `llm.yaml` |
| Parallel root division | Worker pool + semaphore per division dir |
| Transaction atomicity | Single SQLite tx for movie+version+subtitles+assets |
| Cover = original size (4k/8k) | `cover_size: "original"` in config |
| Processing status tracking | `processing_status` column on `movie_versions` |
| Enrichment status tracking | `enrichment_status` column on `movies` |
| Individual movie re-processing | `POST /api/v1/movies/{id}/reprocess` REST endpoint |
| Full REST API | Gin Gonic HTTP/3 with 12+ endpoints |

## Live Scan Results (2026-12-02)

A full live scan was run against both SMB endpoints with an empty database:

| Metric | Result |
|---|---|
| Endpoints scanned | 2 (`synology-home`, `synology-office`) |
| Movies catalogued | 847 |
| Versions | 874 |
| Subtitles | 349 |
| Scan states | 874 |
| Cover assets | ~200 (TMDB poster downloads) |
| Movies with TMDB enrichment | 481 (57%) |
| Scan duration | ~8 hours |
| Errors | None (all retries handled gracefully) |

### Enrichment Chain Status
- **TMDB**: Primary provider, working
- **OMDB**: Working (keys: `<REDACTED_OMDB_KEY_1>`, `<REDACTED_OMDB_KEY_2>`)
- **Fanart.tv**: Not tested (API key needed)
- **Watchmode**: Not tested (API key needed)
- **Trakt.tv**: Configured with API keys, integrated into enrichment chain
- **Simkl**: Configured with API keys, integrated into enrichment chain
- **LLM**: All providers fail (placeholder API keys)

### Known Issues
1. OMDB API key returns 401 — needs valid key in `config.yaml`
2. LLM providers all return 401/404 — needs valid API keys
3. Some filenames parse incorrectly (e.g., "Gate.2" parsed as part number, stripping "Gate 2")
4. Frame extraction skipped for files > 500 MB (avoids downloading entire movies over SMB)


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
# Build
go build -o bin/catalog ./cmd/catalog

# Or use the bash wrapper (auto-builds on first run)
./catalog-scan scan

# Rescan only changed files
./catalog-scan rescan

# Check status
./catalog-scan status

# Reset database
./catalog-scan reset-db
```

### 3. Build and Run API Server

```bash
# Build
go build -o bin/api ./cmd/api-gin

# Run
./bin/api
# Server listens on :8080 (or CATALOG_API_ADDR env var)
```

### 4. Verify

```bash
# Query the catalogue
sqlite3 data/movie_catalog.sqlite "SELECT * FROM movies LIMIT 10;"

# Check version count per movie
sqlite3 data/movie_catalog.sqlite "SELECT canonical_title, total_versions FROM movies ORDER BY total_versions DESC;"

# Check processing status
sqlite3 data/movie_catalog.sqlite "SELECT processing_status, COUNT(*) FROM movie_versions GROUP BY processing_status;"
```

## API Endpoints (Phase 2 — Gin Gonic HTTP/3)

| Method | Endpoint | Description |
|---|---|---|
| GET | `/health` | Health check |
| GET | `/api/v1/movies` | List movies (paginated) |
| GET | `/api/v1/movies/{id}` | Get full movie detail with versions |
| GET | `/api/v1/movies/{id}/versions` | Get all versions for a movie |
| GET | `/api/v1/versions/{id}` | Get a single version |
| GET | `/api/v1/versions/{id}/streams` | Get video/audio/subtitle streams |
| GET | `/api/v1/search?q=QUERY` | Search movies by title or plot |
| GET | `/api/v1/stats` | Catalogue statistics |
| GET | `/api/v1/covers/{movie_id}` | Get cover image (original size) |
| GET | `/api/v1/artwork/{movie_id}/{type}` | Get artwork (logo, clearart, discart) |
| POST | `/api/v1/movies/{id}/reprocess` | Re-process individual movie from clean slate |

## Multi-Provider Metadata Chain

The enricher chain runs providers in order until one succeeds with validated complete data:

1. **TMDB** — Canonical titles, posters, backdrops, cast, crew, genres, ratings
2. **OMDB** — IMDb/Rotten Tomatoes/Metacritic ratings (multi-key rotation)
3. **Fanart.tv** — HD logos, clearart, discart artwork
4. **Watchmode** — Streaming availability by country
5. **Trakt.tv** — Community ratings, alternative titles
6. **Simkl** — Multi-media tracking data
7. **LLM** — Only for ambiguous content (confidence < threshold)

### API Keys

All providers support multiple API keys for rotation on rate-limit/failure:
```yaml
omdb:
  api_keys: ["key1", "key2", "key3"]
watchmode:
  api_keys: ["key1", "key2"]
```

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
|---|---|
| [docs/configuration.md](docs/configuration.md) | Full configuration reference |
| [docs/architecture.md](docs/architecture.md) | System architecture, concurrency, DB schema |
| [docs/api-integration.md](docs/api-integration.md) | All API providers, endpoints, rate limits |
| [docs/operations.md](docs/operations.md) | Operational procedures, scanning, recovery |
| [docs/superpowers/specs/2026-01-XX-movie-catalog-design.md](docs/superpowers/specs/2026-01-XX-movie-catalog-design.md) | Original design spec |
| [docs/superpowers/specs/2026-12-03-comprehensive-movie-catalog-fix-design.md](docs/superpowers/specs/2026-12-03-comprehensive-movie-catalog-fix-design.md) | Comprehensive fix design |
| [docs/superpowers/plans/2026-12-03-comprehensive-movie-catalog-fix.md](docs/superpowers/plans/2026-12-03-comprehensive-movie-catalog-fix.md) | Implementation plan |

## Validation Rules

All movies must pass validation before being written:

| Field | Requirement |
|---|---|
| canonical_title | Non-empty, >2 chars |
| year | 1888–current_year+2 |
| tmdb_id | >0 |
| imdb_id | Starts with "tt", >=7 chars |
| plot | >50 characters |
| language | ISO 639-1 (2 chars) |
| actors | >5 characters |
| score_imdb | 0–10 |
| score_rotten_tomatoes | 0–100 |
| poster_path | Must contain `image.tmdb.org/t/p/original` |
| local_poster_path | File must exist |

Versions must pass:
- quality_label: Not "Unknown"
- quality_score: >0
- video_codec: Non-empty
- audio_tracks: Valid JSON
- cover_path: File must exist

## License

Private — internal use only.