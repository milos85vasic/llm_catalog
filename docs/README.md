# Documentation

This directory contains all documentation, design specs, and operational materials for the Movie Catalog Utility (Phase 1).

| Document | Purpose |
|----------|---------|
| `configuration.md` | Full configuration reference for `config.yaml` and `llm.yaml`, including `.example` usage |
| `architecture.md` | System design, concurrency model, race-condition/deadlock safety, DB schema |
| `api-integration.md` | TMDB and OMDB API contracts, endpoints used, rate limiting |
| `operations.md` | Scanning, rescanning, DB reset, recovery, error handling |
| `superpowers/specs/` | Approved design documents (brainstorming gate) |

All configuration files that contain secrets (`config.yaml`, `llm.yaml`) are **git-ignored**. Committed `.example` templates show the expected shape without credentials.

Assets (`assets/covers`, `assets/thumbnails`, `assets/frames`) are **git-ignored** and regenerated locally. Only `assets/.gitkeep` is versioned, so the directory survives a clone. Committing downloaded or generated media is forbidden: the repository must stay free of obtained content and of anything specific to one operator's library.
