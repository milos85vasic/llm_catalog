# Operations

## Commands (via bash wrapper)

```bash
# Initial full scan of all configured endpoints
./catalog-scan scan

# Efficient rescan — only new/changed titles
./catalog-scan rescan

# Delete database and start over
./catalog-scan reset-db

# Show catalogue summary
./catalog-scan status

# Show version
./catalog-scan version
```

## Rescanning Strategy

1. The scanner walks each endpoint recursively.
2. For each video file, it computes a fingerprint (path + size + mtime + hash).
3. It compares against `scan_state` from the previous run.
4. Only new or changed files are sent to metadata enrichment + thumbnail generation.
5. Unchanged files are skipped — this makes rescans fast even with millions of titles.

## Starting Over (Empty DB)

```bash
./catalog-scan reset-db
./catalog-scan scan
```

## Error Handling & Recovery

- **Network errors:** Retry up to `max_retries` times with exponential backoff.
- **API rate limits:** Respect `rate_limit_per_second`; queue and delay as needed.
- **Corrupted video files:** Logged as errors; skipped; scan continues.
- **LLM provider failure:** Falls back to next provider in chain by quality score.
- **Database write errors:** Transaction rolled back; error logged; scan continues.
- **SMB connection loss:** Reconnect with backoff; resume from last scanned directory.

All errors are recorded in `scan_logs` and the log file (`logs/catalog.log`).

## Git Versioning

- **Committed:** Source code, `.example` config templates, docs, `assets/` (covers/thumbnails/frames).
- **Git-ignored:** `config.yaml`, `llm.yaml`, `data/*.sqlite`, `logs/`, compiled binaries.

Commit regularly with descriptive messages. Example:

```bash
git add -A
git commit -m "feat: initial project structure with config and docs"
```
