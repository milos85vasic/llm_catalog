# Movie Catalog Utility

Phase 1 of the movie catalogue system. A **Go** utility with a **bash wrapper** that recursively scans SMB (SMV) network shares, detects movies, enriches them via open-source movie databases (TMDB primary, OMDB fallback), generates thumbnails, and persists everything to a **SQLite** database. LLM is used only for ambiguous content, with a configurable provider chain and strictly sequential execution.

## Directory Layout

```
llm_catalog/
├── .gitignore               # Ignores configs, binaries, logs, DBs
├── config.yaml              # Git-ignored runtime config (credentials here)
├── config.yaml.example      # Committed config template (no secrets)
├── llm.yaml                 # Git-ignored LLM provider chain (API keys here)
├── llm.yaml.example         # Committed LLM config template (no secrets)
├── go.mod                   # Go module definition
├── README.md                # This file
├── catalog-scan             # Bash wrapper (entry point)
├── cmd/
│   └── catalog/
│       └── main.go          # Go binary entry point
├── internal/
│   ├── config/              # Configuration loading (config.yaml + llm.yaml)
│   ├── db/                  # SQLite schema, migrations, queries
│   ├── scanner/             # Recursive SMB walker, change detection, workers
│   ├── metadata/            # TMDB + OMDB API clients, enrichment
│   ├── llm/                 # LLM provider chain, sequential execution, fallback
│   ├── assets/              # Thumbnail/covers/frame generation (OpenCV)
│   └── smb/                 # SMB/SMV client abstraction
├── assets/                  # Git-versioned: covers, thumbnails, frames
│   ├── covers/
│   ├── thumbnails/
│   └── frames/
├── data/                    # SQLite DB + scan state (git-ignored)
├── logs/                    # Log output (git-ignored)
└── docs/
    ├── README.md
    ├── configuration.md     # Config reference + .example usage
    ├── architecture.md      # System design, concurrency, race-condition safety
    ├── api-integration.md   # TMDB/OMDB API contracts
    ├── operations.md        # Scanning, rescanning, recovery, DB reset
    └── superpowers/specs/
        └── 2026-01-XX-movie-catalog-design.md  # Approved design doc
```

## Quick Start

### 1. Configure

Copy the example configs and fill in your values:

```bash
cp config.yaml.example config.yaml
cp llm.yaml.example llm.yaml
```

`config.yaml` contains your TMDB API key, SMB credentials, and paths. It is **git-ignored** — never commit it.

`llm.yaml` defines your LLM provider chain (sorted by preference, top first). It is also **git-ignored**.

### 2. Build

```bash
go build -o catalog ./cmd/catalog
```

### 3. Run via bash wrapper

```bash
./catalog-scan scan
./catalog-scan rescan       # Only processes new/changed titles
./catalog-scan reset-db     # Start over with an empty database
./catalog-scan --help
```

## Configuration

| File | Purpose | Git status |
|------|---------|------------|
| `config.yaml` | Endpoints, DB, assets, scanner, TMDB/OMDB, logging | **Ignored** (contains secrets) |
| `config.yaml.example` | Template for `config.yaml` | Committed |
| `llm.yaml` | LLM provider chain (top = best, then fallbacks) | **Ignored** (contains API keys) |
| `llm.yaml.example` | Template for `llm.yaml` | Committed |

See `docs/configuration.md` for full reference.

## LLM Usage Policy

- LLM is invoked **only when deterministic detection fails** (e.g., bare `.avi`/`.mkv` with no metadata).
- Execution is **strictly sequential** — one LLM request at a time.
- Providers are tried in order; on quality-score failure the system falls back to the next provider.
- Concurrency is configurable (`llm.execution.max_concurrent`, default `1`).

## Assets

Covers, thumbnails, and video frames are generated and stored under `assets/`. These are **git-versioned** so the catalogue is self-contained.

## Database

SQLite database at `data/movie_catalog.sqlite` (git-ignored). Schema includes:

- `movies` — canonical title, year, total version count
- `movie_versions` — per-directory instance with path, endpoint, remote URL, quality, subtitle languages
- `subtitles` — detected subtitle tracks and languages
- `assets` — generated cover/thumbnail/frame paths per version
- `scan_state` — per-directory fingerprints for efficient rescan

See `docs/architecture.md` for the full schema.

## Endpoints

One or more endpoints can be configured in `config.yaml`. Each is scanned and merged into a single consistent catalogue. Currently supported protocol: **SMV (SMB)**. FTP, NFS, HTTPS, and WebDAV are planned for future phases.

Each catalogued movie version stores its **remote URL** (endpoint + path) for direct access.

## Rescanning

Rescans are efficient: only new or changed titles are processed. Unchanged files are skipped based on size + mtime + optional hash fingerprinting.

## Phase 1 Status

**In progress.** Once the full scan of the provided SMB endpoint is complete, deterministic, and validated against machine-produced evidence, Phase 2 (client applications) begins.

## License

Private / internal use.
