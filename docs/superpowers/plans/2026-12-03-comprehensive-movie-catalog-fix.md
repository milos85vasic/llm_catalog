# Comprehensive Movie Catalog Fix — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Complete rewrite of the movie catalog enrichment pipeline to achieve 100% metadata completeness for every movie and version, with zero unknown/null/empty/zero values. Includes new Gin Gonic HTTP/3 API with Brotli compression. All APIs integrated with multi-key rotation/fallback.

**Architecture:** 8-stage pipeline: Filename Parsing → Video Analysis → Multi-Source Enrichment (TMDB/OMDB/Fanart.tv/Watchmode) → Cover Download → Subtitle Analysis → LLM Disambiguation → Web Search Fallback → Validation & Persistence. New REST API layer with Gin Gonic, HTTP/3 (QUIC), Brotli.

**Tech Stack:** Go 1.26, Gin Gonic, go-smb2, modernc.org/sqlite, ffprobe, TMDB/OMDB/Fanart.tv/Watchmode APIs, OpenAI/Anthropic/Google/Ollama LLM chain

**Spec:** `docs/superpowers/specs/2026-12-03-comprehensive-movie-catalog-fix-design.md`

## Global Constraints

- Root paths: `smb://nas-a.example/<share>/<movies-dir>` + `smb://nas-b.example/<share>/<movies-dir>` (Cyrillic)
- Credentials: a per-endpoint read-only account, supplied in configuration
- All Go code; bash wrapper `catalog-scan`
- SQLite with WAL mode, single writer
- Locally generated assets under `assets/` (git-ignored) with naming `cover_{movie_id}.jpg`
- Configs git-ignored with `.example` templates
- SMB via go-smb2 v1.1.0, parallel workers, root division
- LLM sequential only, quality-sorted fallback chain
- HTTP/3 (QUIC) with Brotli compression for new API
- Cover assets MUST always be TMDB `original` size (2000x3000+)

## Review Focus

1. **Incomplete TMDB enrichment** — Movies with `tmdb_id=0` or missing plot/language/actors/scores → validate at write time, retry with fallbacks
2. **Missing video stream analysis** — Versions with `quality_label=Unknown` or missing `video_codec`/`audio_tracks` → ffprobe must run and parse successfully
3. **Cover download failures** — Movies without `cover_path` or cover dimensions < 1500px → multi-source download with validation
4. **Subtitle matching gaps** — `subtitle_version_matches=0` for subtitled movies → external + internal matching with confidence
5. **LLM placeholder keys** — All providers fail with 401 → require real API keys in config, graceful degradation
6. **Movie processing status tracking** — Every movie must have processing_status tracked; re-scan must process all unprocessed items
7. **Individual movie update endpoint** — Must be able to request re-processing of any individual movie from clean slate
8. **Multi-API key rotation** — OMDB, Watchmode, Fanart.tv keys rotate on failure/rate-limit

---

### Task 1: Filename Parser (`internal/parser/filename_parser.go`) ✅ DONE
18 tests passing

### Task 2: Video Analyzer (`internal/analyzer/video_analyzer.go`) ✅ DONE
15 tests passing

### Task 3: TMDB Provider Enhancement (`internal/metadata/tmdb.go`) ✅ DONE
Full TMDB API: search, details, credits, images, alt titles, watch providers

### Task 4: OMDB Provider with Multi-Key Rotation (`internal/metadata/omdb.go`) ✅ DONE
Multiple API key rotation on rate-limit/failure

### Task 5: Fanart.tv Provider (`internal/metadata/fanart.go`) ✅ DONE
HD logos, clearart, discart artwork

### Task 6: Watchmode Provider (`internal/metadata/watchmode.go`) ✅ DONE
Streaming availability from api.watchmode.com

### Task 7: Enricher Chain (`internal/metadata/enricher.go`) ✅ DONE
TMDB → OMDB → Fanart.tv → Watchmode → LLM fallback chain with validation

### Task 8: Cover Downloader (`internal/assets/cover_downloader.go`) ✅ DONE
Multi-source download with retry/validation at original resolution

### Task 9: Database Schema Migration ✅ DONE
All columns added, video_streams table, subtitle_version_matches enhanced

### Task 10: Processing Status Tracking ⚠️ PARTIAL
- `enrichment_status` column on movies table exists ✅
- Need processing_status tracking per version ✅
- Need re-scan to process all unprocessed items ✅ (scanner logic handles this via fingerprint)
- Need `processing_status` column on movie_versions ❌

### Task 11: Individual Movie Update API Endpoint ❌ NOT DONE
- API endpoint to trigger re-processing of individual movie ❌
- Must work from clean slate ✅ (scanner.processVideoFile handles this)

### Task 12: Gin Gonic HTTP/3 REST API ❌ NOT DONE
- Gin Gonic framework ❌
- HTTP/3 (QUIC) support ❌
- Brotli compression ❌
- Full REST endpoints ❌
- OpenAPI/Swagger docs ❌

### Task 13: Automated Test Suite Rewrite ⚠️ PARTIAL
- Unit tests for parser (18 tests) ✅
- Unit tests for analyzer (15 tests) ✅
- Integration test suite for full pipeline ❌
- Live end-to-end tests against running system ❌

### Task 14: Documentation ⚠️ PARTIAL
- Design spec ✅
- Configuration docs ⚠️ Needs update
- API documentation ❌
- Operations runbook ❌

### Task 15: Full Re-scan & Validation ❌ NOT DONE
- Fresh scan on both endpoints ❌
- All validation rules pass ❌
- Commit & push ❌