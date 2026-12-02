# LLM Movie Catalog Utility

A Phase 1 movie cataloguing utility written entirely in Go, with a thin bash wrapper (`catalog-scan`). Recursively scans an SMB movie library, detects movies, enriches metadata via TMDB/OMDB, generates git-versioned thumbnails, and persists to SQLite. LLM is used only for ambiguous content via a sequential, fallback-capable provider chain.

## Architecture

```
llm_catalog/
├── catalog-scan          # Bash wrapper (thin, calls the Go binary)
├── fcm                   # LLM provider chain dispatcher (git-ignored)
├── config.yaml           # Runtime config (git-ignored, credentials)
├── config.yaml.example   # Committed example template
├── llm.yaml              # LLM provider chain (git-ignored)
├── llm.yaml.example      # Committed example template
├── go.mod                # Go module definition
├── cmd/catalog/main.go   # Go binary entry point
├── bin/catalog           # Built binary (git-ignored)
├── assets/               # Covers, thumbnails, frames (git-versioned)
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
│   └── superpowers/specs/
│       └── 2026-01-XX-movie-catalog-design.md
└── internal/
    ├── config/           # YAML config loading + validation
    ├── db/               # SQLite schema + CRUD (transactions)
    ├── scanner/          # SMB walker, fingerprinting, enrichment, asset gen
    ├── metadata/         # TMDB + OMDB enrichers, rate limiter
    ├── llm/              # Sequential provider chain with fallback
    ├── assets/           # Cover/thumbnail/frame generation via ffmpeg
    └── smb/              # go-smb2 SMB client
```

## Constraints & Design Decisions

| Constraint | Implementation |
|---|---|
| SMB root `smb://synology4.local/data18/Филмovi` | `config.yaml` endpoints, go-smb2 v1.1.0 client |
| Credentials `reader` / `WhiteSnake8587` | In `config.yaml`, git-ignored |
| All Go + bash wrapper | `cmd/catalog/main.go` + `catalog-scan` |
| SQLite, create-if-missing | `internal/db/schema.go` `Open()` + `Migrate()` |
| Rescan only new/changed | Fingerprint = path + size + mtime + SHA256 hash |
| Multiple versions per title | `movie_versions` table, `movies.total_versions` counter |
| LLM only when deterministic fails | `detectFromFilename` → OpenCV cross-check → LLM fallback |
| Strictly sequential LLM | `sync.Mutex` in `llm.Client` |
| Provider chain sorted by quality | `llm.yaml` `quality_score`, descending sort |
| 3–5 fallback providers | OpenAI(100) → Anthropic(85) → OpenAI(70) → Ollama(50) |
| OpenCV deterministic cross-check | ffprobe metadata probe before LLM |
| TMDB primary, OMDB fallback | `internal/metadata` `Enricher` chain |
| Assets under `assets/`, git-versioned | `internal/assets` Manager, not in `.gitignore` |
| Configs git-ignored + `.example` templates | `.gitignore` ignores `config.yaml`, `llm.yaml` |
| Parallel root division | Worker pool + semaphore per division dir |
| Transaction atomicity | Single SQLite tx for movie+version+subtitles+assets |
| Cover = original size (4k/8k) | `cover_size: "original"` in config |

## Quick Start

### 1. Configure

```bash
cp config.yaml.example config.yaml
cp llm.yaml.example llm.yaml
# Edit config.yaml with your SMB credentials and TMDB API key
# Edit llm.yaml with your LLM provider API keys
```

### 2. Build and Run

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

### 3. Verify

```bash
# Query the catalogue
sqlite3 data/movie_catalog.sqlite "SELECT * FROM movies LIMIT 10;"

# Check version count per movie
sqlite3 data/movie_catalog.sqlite "SELECT canonical_title, total_versions FROM movies ORDER BY total_versions DESC;"
```

## Phase 2 — HTTP API Server (Client Applications)

The Phase 2 API server reads from the SQLite catalogue and serves cover images with on-the-fly resizing for 4k/8k backgrounds.

### Build and Run

```bash
# Build
go build -o bin/api ./cmd/api

# Run
./bin/api
# Server listens on :8080
```

### Endpoints

| Endpoint | Description |
|---|---|
| `GET /health` | Health check |
| `GET /api/movies?limit=50&offset=0` | List movies (paginated) |
| `GET /api/movies/{id}` | Get movie detail with all versions |
| `GET /api/versions/{id}` | Get a single version |
| `GET /api/search?q=terminator&limit=10` | Search movies by title or plot |
| `GET /api/covers/{version_id}?size=w500` | Serve cover (original or resized) |
| `GET /api/thumbnails/{version_id}/low` | Serve low-res thumbnail |
| `GET /api/thumbnails/{version_id}/high` | Serve high-res thumbnail |

### Cover Resizing

Covers are stored at `original` resolution (from TMDB `original` poster size). Clients can request a resized version via the `size` query parameter:

```
GET /api/covers/42?size=w500   # 500px wide, auto height
GET /api/covers/42?size=w1000  # 1000px wide, auto height
GET /api/covers/42?size=original  # Full-resolution original
```

Resized covers are cached in memory for the server lifetime.

## LLM Provider Chain

Edit `llm.yaml` to configure providers sorted by quality (highest first):

```yaml
providers:
  - name: openai
    enabled: true
    quality_score: 100
    model: gpt-4
    api_key_env: OPENAI_API_KEY
  - name: anthropic
    enabled: true
    quality_score: 85
    model: claude-3-haiku
    api_key_env: ANTHROPIC_API_KEY
  - name: openai
    enabled: true
    quality_score: 70
    model: gpt-3.5-turbo
    api_key_env: OPENAI_API_KEY
  - name: ollama
    enabled: true
    quality_score: 50
    model: llama3
    base_url: http://localhost:11434
```

LLM is invoked **only** when filename parsing + OpenCV cross-check cannot deterministically identify a movie.

## Documentation

| Doc | Description |
|---|---|
| [docs/configuration.md](docs/configuration.md) | Full config reference |
| [docs/architecture.md](docs/architecture.md) | System architecture |
| [docs/api-integration.md](docs/api-integration.md) | TMDB/OMDB API integration |
| [docs/operations.md](docs/operations.md) | Operational procedures |
| [docs/superpowers/specs/2026-01-XX-movie-catalog-design.md](docs/superpowers/specs/2026-01-XX-movie-catalog-design.md) | Approved design spec |

## License

Private — internal use only.