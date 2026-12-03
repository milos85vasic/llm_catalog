# Movie Catalog Utility — Design Spec (Phase 1)

## Intent & Why

Build a robust, recursive movie catalogue for a private SMB movie library. The library may contain millions of titles across nested directories, with duplicates across paths. We need a SQLite catalogue with per-version instances, efficient change-based rescans, TMDB/OMDB enrichment, locally generated thumbnails, and LLM-assisted detection only for ambiguous content. LLM usage must be sequential, configurable, and fall back across 3–5 providers sorted by quality.

## Goals

1. Fully recursive SMB (SMV) scan of one or more endpoints.
2. Detect movie files; populate SQLite DB; create DB if missing.
3. Support multiple versions/instances per title across directories; track total version count.
4. Enrich via TMDB (primary) + OMDB (fallback): title, year, plot, actors, language, IMDB/RT scores, quality, subtitles.
5. Generate low + high quality thumbnails; store under `assets/`; git-version assets.
6. Store remote URL per version for direct access.
7. Efficient rescan: only new/changed titles processed.
8. Parallelized scanning via root division into workers; race-condition/deadlock safe.
9. LLM only for ambiguous content; sequential execution; configurable provider chain sorted by quality; fallback to 3–5 alternatives.
10. OpenCV deterministic cross-check for ambiguous content.
11. Full error handling + recovery; enterprise-grade.
12. Bash wrapper calling Go utility; all Go codebase.
13. Full docs under `docs/`; README at root; `.example` committed configs; `.gitignore` ignores real configs.
14. Commit and push regularly.

## Non-Goals (Phase 1)

- Client applications (Phase 2).
- FTP, NFS, HTTPS, WebDAV (planned, not Phase 1).
- Real-time monitoring / inotify.

## Constraints

- All code in Go.
- Bash wrapper is the entry point.
- SQLite for DB (single file, WAL mode).
- LLM sequential (configurable concurrency).
- Assets and configs both git-ignored; `.example` templates are versioned.
- One or more endpoints merged into single catalogue.

## Approaches Considered

| Approach | Verdict |
|----------|---------|
| Go utility + bash wrapper | **Selected** — satisfies all constraints. |
| Python utility | Rejected — violates "all Go" requirement. |
| Microservices | Rejected — over-engineered for MVP. |

## Components

1. `cmd/catalog/main.go` — CLI, command dispatch (scan/rescan/reset-db/status/version).
2. `internal/config` — Loads `config.yaml` + `llm.yaml`.
3. `internal/db` — SQLite schema, migrations, queries, transactions.
4. `internal/scanner` — Recursive walker, change detection, worker pool, root division.
5. `internal/metadata` — TMDB + OMDB clients.
6. `internal/llm` — Provider chain, sequential, fallback.
7. `internal/assets` — Thumbnails, covers, frames, OpenCV.
8. `internal/smb` — SMB client abstraction.

## Concurrency Model

- Worker pool: `worker_count` goroutines.
- Root division at `root_division_depth`: split root into subtrees, one per worker.
- DB: single writer mutex, WAL mode, short transactions.
- LLM: sequential mutex, one request at a time.
- Rate limiting: token bucket per API.

## Change Detection

Fingerprint = path + size + mtime + sha256 hash. Stored in `scan_state`. Rescan compares and processes only deltas.

## LLM Gating

Only when filename + OpenCV cannot deterministically identify a movie. Sequential execution. Provider chain by quality score; fallback on failure.

## Assets

Low/high thumbnails + frames under `assets/`. Git-ignored and regenerated locally. Referenced from `movie_versions`.

## Remote URL

Each `movie_versions.remote_url` = endpoint + path, for direct access.

## Approval

This design is the basis for implementation. No product code is written until this spec is approved.
