# Documentation

This directory contains all documentation, design specs, and operational materials for the Movie Catalog Utility (Phase 1).

| Document | Purpose |
|----------|---------|
| `configuration.md` | Full configuration reference for `config.yaml` and `llm.yaml`, including `.example` usage |
| `architecture.md` | System design, concurrency model, ffprobe analysis pipeline, DB schema, provider state |
| `api-integration.md` | Every metadata/artwork/streaming provider contract, the enrichment acceptance/validation gates, provider states, and the REST API surface |
| `providers/architecture.md` | Provider contracts and capability interfaces, registry selection rules, runtime loading of external providers, the out-of-process plugin protocol, and the Go SDK |
| `providers/plugin-protocol.md` | Normative specification of the external provider protocol (`llm-catalog.provider.v1`): transport, framing, every method and payload, every error code, the timeout expectation, versioning |
| `providers/simkl.md` | Why Simkl is registered disabled and deferred, what the operator must do for live use, and how to boot it locally against the fixture |
| `operations.md` | Scanning, rescanning, DB reset, provider health and states, recovery, backup, local CI, error handling |
| `superpowers/specs/` | Approved design documents (brainstorming gate) |
| `superpowers/plans/` | Implementation plans derived from those specs |

Code-side material that documents behaviour and is worth reading directly:

| Location | Purpose |
|----------|---------|
| `../examples/providers/python/README.md` | The non-Go reference provider: how to run it, verify it, and register it via `external_providers` |
| `../specs/002-external-provider-sdk/` | Feature 002 spec, plan, tasks and progress: runtime loading, the `catalog plugin` commands, Python reference provider |
| `../specs/003-machine-readable-api-contract/` | Feature 003 spec and progress: an OpenAPI contract with drift detection (in flight) |

All configuration files that contain secrets (`config.yaml`, `llm.yaml`) are **git-ignored**. Committed `.example` templates show the expected shape without credentials.

## Where large files live

Nothing large is ever written into the repository. Every growing location resolves from the `storage` section of `config.yaml` and defaults under **`/mnt/DATA7TB/llm_catalog`** (the large data volume; the root filesystem on the reference workstation is full):

| Location | Default |
|---|---|
| SQLite catalogue | `/mnt/DATA7TB/llm_catalog/data/movie_catalog.sqlite` |
| Covers | `/mnt/DATA7TB/llm_catalog/assets/covers` |
| Thumbnails | `/mnt/DATA7TB/llm_catalog/assets/thumbnails` |
| Video frames | `/mnt/DATA7TB/llm_catalog/assets/frames` |
| Scratch (`TMPDIR`) | `/mnt/DATA7TB/llm_catalog/tmp` |
| Logs | `/mnt/DATA7TB/llm_catalog/logs/catalog.log` (resolved path only — nothing writes it today; both binaries log to stderr) |
| Rescan state | `/mnt/DATA7TB/llm_catalog/state/scan_state.json` (resolved path only — change detection lives in the `scan_state` table) |

Set `storage.base_dir` to relocate all of it at once; `database.path` and `assets.root` remain available as per-component overrides. See [configuration.md — storage](configuration.md#storage) and [operations.md — Disk Layout and Disk-Safety](operations.md#disk-layout-and-disk-safety).

Assets (`<base_dir>/assets/{covers,thumbnails,frames}`) are **git-ignored** and regenerated locally; the in-repo `assets/` holds only `.gitkeep` so the directory survives a clone. Committing downloaded or generated media is forbidden: the repository must stay free of obtained content and of anything specific to one operator's library. The asset tree is regenerable, so deleting it is always safe — only the SQLite catalogue is irreplaceable.
