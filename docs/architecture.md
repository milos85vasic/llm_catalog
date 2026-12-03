# Architecture

## Overview

The Movie Catalog Utility is a single Go binary (`catalog`) driven by a bash wrapper (`catalog-scan`). It scans SMB (SMV) network shares recursively, detects movies, enriches metadata via TMDB/OMDB, generates thumbnails, and persists to SQLite.

## Modules

| Module | Responsibility |
|--------|---------------|
| `cmd/catalog` | CLI entry point, command dispatch |
| `internal/config` | Loads `config.yaml` + `llm.yaml`, validates, exposes config structs |
| `internal/db` | SQLite schema, migrations, queries, transactions |
| `internal/scanner` | Recursive SMB walker, change detection, worker pool, root division |
| `internal/metadata` | TMDB + OMDB API clients, movie enrichment |
| `internal/llm` | Provider chain, sequential execution, fallback, quality scoring |
| `internal/assets` | Thumbnail/covers/frame generation, OpenCV integration |
| `internal/smb` | SMB/SMV client abstraction |

## Concurrency & Race-Condition Safety

- **Worker pool:** `scanner.worker_count` goroutines, each assigned a directory subtree divided at `root_division_depth`.
- **Root division:** The root is split into N chunks by walking to `root_division_depth`, then each chunk is assigned to one worker. This avoids re-walking shared prefixes.
- **Database access:** SQLite with WAL mode; a single writer connection with mutex-protected writes. All mutations go through serialized transactions.
- **Scan state:** Per-directory fingerprints (path + size + mtime + hash) stored in `scan_state`. Updated atomically per directory.
- **Rate limiting:** Token-bucket limiter per API (TMDB/OMDB) to respect `rate_limit_per_second`.
- **LLM execution:** Strictly sequential — a mutex guards the LLM request queue. One provider at a time, fallback on quality failure.

### Deadlock Prevention

- Lock ordering: config (read-only after init) → DB writer mutex → scanner worker mutexes → LLM sequential mutex.
- No nested locks across workers; each worker owns its directory subtree exclusively.
- SQLite write transactions are kept short; reads use separate connections in WAL mode.

## Change Detection & Efficient Rescan

Each versioned movie file is fingerprinted by:
- Path
- Size
- Modification time
- Optional hash (sha256 by default)

On rescan:
1. Walk directories, compare fingerprints against `scan_state`.
2. Process only new or changed files.
3. Skip unchanged files entirely.
4. Update `scan_state` atomically per directory.

## Database Schema

```sql
movies (
  id INTEGER PRIMARY KEY,
  canonical_title TEXT NOT NULL,
  year INTEGER,
  tmdb_id INTEGER,
  imdb_id TEXT,
  plot TEXT,
  language TEXT,
  actors TEXT,
  score_imdb REAL,
  score_rotten_tomatoes REAL,
  total_versions INTEGER DEFAULT 0,
  created_at TEXT,
  updated_at TEXT
);

movie_versions (
  id INTEGER PRIMARY KEY,
  movie_id INTEGER REFERENCES movies(id),
  endpoint_id TEXT NOT NULL,
  directory_path TEXT NOT NULL,
  file_path TEXT NOT NULL,
  remote_url TEXT NOT NULL,
  quality TEXT,
  subtitle_languages TEXT,
  cover_path TEXT,
  thumbnail_low_path TEXT,
  thumbnail_high_path TEXT,
  frame_paths TEXT,
  fingerprint TEXT,
  created_at TEXT,
  updated_at TEXT
);

subtitles (
  id INTEGER PRIMARY KEY,
  version_id INTEGER REFERENCES movie_versions(id),
  language TEXT,
  path TEXT,
  format TEXT
);

assets (
  id INTEGER PRIMARY KEY,
  version_id INTEGER REFERENCES movie_versions(id),
  type TEXT,      -- cover | thumbnail-low | thumbnail-high | frame
  path TEXT,
  width INTEGER,
  height INTEGER,
  file_size INTEGER
);

scan_state (
  id INTEGER PRIMARY KEY,
  directory_path TEXT NOT NULL,
  file_path TEXT NOT NULL,
  fingerprint TEXT NOT NULL,
  scanned_at TEXT
);

scan_logs (
  id INTEGER PRIMARY KEY,
  endpoint_id TEXT,
  event TEXT,     -- started | completed | error | recovered
  message TEXT,
  created_at TEXT
);
```

## LLM Gating

LLM is invoked **only** when:
1. Filename/metadata cannot deterministically identify a movie, AND
2. OpenCV frame analysis cannot reach `deterministic_threshold`.

When invoked, LLM requests go through the provider chain in order, sequentially, with quality-score fallback.

## Assets

Generated covers, thumbnails, and frames are stored under `assets/` and are **git-ignored**; they are re-creatable from provider metadata plus the source media. Each `movie_versions` row references its asset paths.

## Endpoints & Remote URLs

Each `movie_versions` row stores `remote_url` — the endpoint + path — enabling direct access to each version from its original location.

## Phases

- **Phase 1 (this build):** Scanner, DB, metadata enrichment, assets, LLM gating, SMB support.
- **Phase 2:** Client applications reading from the DB (TBD).
