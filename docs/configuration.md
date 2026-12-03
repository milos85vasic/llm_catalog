# Configuration Reference

Two configuration files drive the utility:

- `config.yaml` — runtime configuration (endpoints, DB, scanner, TMDB, logging). **Git-ignored.**
- `llm.yaml` — LLM provider chain. **Git-ignored.**

Committed templates: `config.yaml.example` and `llm.yaml.example`. Copy them and fill in your own values.

## config.yaml

### endpoints (list)
One or more endpoints to scan. All are merged into a single consistent catalogue.

| Field | Type | Description |
|-------|------|-------------|
| id | string | Unique endpoint identifier |
| name | string | Human-readable name |
| type | string | Protocol: `smv` (SMB), `ftp`, `nfs`, `https`, `webdav` |
| root | string | Root path/URL to scan recursively |
| username | string | Auth username (SMB: `reader`) |
| password | string | Auth password (set in local `config.yaml` — never commit it) |
| domain / workgroup | string | SMB domain/workgroup |
| port | int | SMB port (default 445) |
| timeout_seconds | int | Operation timeout |
| max_concurrent_listings | int | Parallel directory listings |

### database
| Field | Type | Description |
|-------|------|-------------|
| path | string | SQLite DB file path (`./data/movie_catalog.sqlite`) |
| wal_mode | bool | Enable WAL mode |
| max_open_connections | int | SQLite connection limit |
| max_idle_connections | int | Idle connection limit |

### assets
| Field | Type | Description |
|-------|------|-------------|
| root | string | Assets root (`./assets`) |
| covers_dir | string | Covers subdirectory |
| thumbnails_dir | string | Thumbnails subdirectory |
| frames_dir | string | Video frames subdirectory |
| cover_size | string | Cover resolution: `original` downloads highest-resolution TMDB poster suitable for 4k/8k backgrounds; clients resize/cache to optimized sizes |
| thumbnail_low_height | int | Low-quality thumbnail height (px) |
| thumbnail_high_height | int | High-quality thumbnail height (px) |
| thumbnail_quality | int | JPEG quality 1–100 |
| thumbnail_format | string | `jpg`, `png`, `webp` |
| generate_video_thumbnails | bool | Extract frames via OpenCV |
| frame_sample_interval_seconds | int | Frame sampling interval |

### scanner
| Field | Type | Description |
|-------|------|-------------|
| worker_count | int | Parallel scanner workers |
| root_division_depth | int | Directory depth at which to divide roots among workers |
| skip_unchanged | bool | Skip unchanged files on rescan |
| hash_algorithm | string | `none`, `md5`, `sha1`, `sha256` |
| video_extensions | list | Video file extensions to detect |
| subtitle_extensions | list | Subtitle file extensions to detect |

### tmdb
| Field | Type | Description |
|-------|------|-------------|
| api_key | string | TMDB API v3 key |
| api_read_access_token | string | TMDB read access token (Bearer auth) |
| base_url | string | `https://api.themoviedb.org/3` |
| image_base_url | string | `https://image.tmdb.org/t/p` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max TMDB requests/sec |
| enable_omdb_fallback | bool | Fall back to OMDB on failure |

### omdb
| Field | Type | Description |
|-------|------|-------------|
| api_keys | list | OMDB API keys (multi-key rotation on rate-limit/failure) |
| api_key | string | Deprecated — use api_keys |
| base_url | string | `https://www.omdbapi.com/` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max OMDB requests/sec |

### watchmode
| Field | Type | Description |
|-------|------|-------------|
| api_key | string | Watchmode API key |
| base_url | string | `https://api.watchmode.com` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max Watchmode requests/sec |

### trakt
| Field | Type | Description |
|-------|------|-------------|
| client_id | string | Trakt.tv client ID |
| client_secret | string | Trakt.tv client secret |
| base_url | string | `https://api.trakt.tv` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max Trakt requests/sec |

### simkl
| Field | Type | Description |
|-------|------|-------------|
| client_id | string | Simkl client ID |
| client_secret | string | Simkl client secret |
| base_url | string | `https://api.simkl.org` |
| timeout_seconds | int | Request timeout |
| rate_limit_per_second | int | Max Simkl requests/sec |

### llm
| Field | Type | Description |
|-------|------|-------------|
| config_path | string | Path to `llm.yaml` |
| sequential | bool | Strictly sequential LLM execution |
| max_concurrent | int | Max concurrent LLM requests (if sequential=false) |
| timeout_seconds | int | Per-request timeout |
| max_retries | int | Retries per provider before fallback |
| only_on_ambiguous | bool | Only invoke LLM when deterministic detection fails |

### opencv
| Field | Type | Description |
|-------|------|-------------|
| enabled | bool | Enable OpenCV cross-check |
| library_path | string | OpenCV library path (empty = bundled) |
| extract_frames | bool | Extract frames from video |
| frames_per_video | int | Frames to extract per video |
| deterministic_threshold | float64 | Confidence threshold for deterministic match |

### rescan
| Field | Type | Description |
|-------|------|-------------|
| full_rescan_hours | int | Full rescan interval (0 = changed-only) |
| detect_changes | bool | Detect file changes via fingerprint |
| state_file | string | Scan state persistence path |

### logging
| Field | Type | Description |
|-------|------|-------------|
| level | string | `debug`, `info`, `warn`, `error` |
| format | string | `text`, `json` |
| output | string | Log file path |
| rotate_max_size_mb | int | Max log size before rotation |
| rotate_max_backups | int | Max rotated log files |

## llm.yaml

Providers sorted by preference (top = best quality). Execution is sequential — one LLM request at a time.

| Field | Type | Description |
|-------|------|-------------|
| providers[].name | string | Provider display name |
| providers[].type | string | `openai`, `anthropic`, `ollama` |
| providers[].base_url | string | API base URL |
| providers[].api_key | string | API key |
| providers[].model | string | Model identifier |
| providers[].max_tokens | int | Max tokens |
| providers[].temperature | float | Sampling temperature |
| providers[].quality_score | int | Quality score (higher = preferred) |
| providers[].enabled | bool | Provider enabled |

### execution
| Field | Type | Description |
|-------|------|-------------|
| sequential | bool | One request at a time |
| max_concurrent | int | Max concurrent (if sequential=false) |
| timeout_seconds | int | Per-request timeout |
| max_retries | int | Retries per provider |
| fallback_below_quality_score | int | Fallback threshold |
| only_on_ambiguous | bool | Only invoke LLM on ambiguous content |
