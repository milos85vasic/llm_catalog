# MASTER TODO — llm_catalog Phase 1 delivery

Autonomous orchestration log. Single source of truth for the backlog.

Legend: `[ ]` open · `[x]` done · `[~]` in flight · `[!]` resolved-after-blocker

## Status

| ID | Workstream | Owner | Status |
|---|---|---|---|
| W1 | Assets FK + missing `created_at` bug | main | [x] |
| W2 | API handler tests (53 cases) | agent:api-tests | [x] |
| W3 | Metadata provider tests (72 cases) | agent:metadata-tests | [x] |
| W4 | LLM package tests (44 cases) | agent:llm-tests | [x] |
| W5 | Assets package tests (45 cases) | agent:assets-tests | [x] |
| W6 | Documentation sync | agent:docs-sync | [x] |
| W7 | Full live scan, both SMB endpoints | main | [~] |
| W8 | DB content audit | main | [ ] |
| W9 | Live REST API smoke test | main | [ ] |
| W10 | `test_phase1.sh` end-to-end run | main | [ ] |
| W11 | Remove empty leftover dirs | main | [x] |

## Bugs found and fixed this cycle

1. **`assets` rows were never written (two independent causes).**
   - `InsertAssetTx` was passed a *movie* ID into `assets.version_id`, which is
     `NOT NULL REFERENCES movie_versions(id)`; FK enforcement rejected it and the
     error was swallowed by `slog.Warn`.
   - `InsertAssetTx`/`InsertAsset` never set `created_at`, also `NOT NULL`, so the
     insert failed unconditionally even with the right ID.
   - Fix: new `insertAssetsTx` runs after `InsertVersionTx` and uses `versionID`;
     both DB functions now write `created_at` and `sha256`; the scanner measures
     real dimensions, byte size and hash via `describeAsset`.
   - Regression test: `TestInsertAssetsTx_UsesVersionID`.

2. **`Reset` always failed** on a database that had never run the provider path:
   it deleted from `provider_state`/`provider_events`, which only exist after
   `EnsureTables`. Fix: schema-aware delete that skips missing tables.

3. **`SQLITE_BUSY` storms.** `PRAGMA busy_timeout` was applied with a one-off
   `Exec`, so only one pooled connection had it. Fix: driver DSN pragmas
   (`journal_mode`, `foreign_keys`, `busy_timeout`, `synchronous`) applied to every
   connection, plus a startup assertion that the timeout is really in effect.

4. **Whole films were downloaded into RAM for thumbnails.**
   `downloadToTemp` read the entire file via `smb.ReadFile` before running ffmpeg,
   and files over 500 MB were silently skipped. Fix: exported
   `analyzer.ServeMedia`, which exposes the SMB file over a loopback HTTP server
   with Range support; ffmpeg now reads `http://127.0.0.1:PORT/media` directly.
   No download, no memory spike, no size cap. Verified live: ffmpeg argv shows the
   HTTP URL and no `catalog-*.mp4` temp file is created.

5. **API returned 500 / failed to scan on NULL columns.** Every metadata column is
   nullable, and `database/sql` cannot `Scan` NULL into a Go value, so list,
   detail and search endpoints broke for most real rows. Fix: `COALESCE` on every
   nullable column.

6. **`POST /api/v1/movies/:id/reprocess` returned 200 for unknown IDs.** Fix: 404.

7. **Corrupt covers were reused forever.** The "already downloaded" check only
   looked at `size > 1024`, bypassing the real validator. Fix: reuse only when
   `validateCover` passes, otherwise re-download.

8. **Orphaned-asset cleanup parsed filenames incorrectly** (chained `Sscanf`
   errors, wrong `err` tested). Fix: `movieIDFromAssetName`.

9. **Watchmode key rotation matched error text** (`strings.Contains(err, "401")`)
   instead of the status code, so a real 401 whose message differed never rotated.
   Fix: typed `providerStatusError` + `isRetryableKeyError`.

10. **LLM chain bugs**: `%w` wrapping a nil error produced a garbage message when
    every provider was skipped; provider failures were recorded twice (in
    `postJSON` and again in `IdentifyMovie`), double-counting every 429/401/403;
    the retry loop slept after the final attempt.

11. **`smb.ReadFile`/`HashFile` never normalised the leading `/`.** go-smb2 rejects
    a leading separator once it converts paths to backslashes, so content hashing
    and subtitle reads failed on every real catalogue path. Fix:
    `smb.NormalizePath`, applied consistently.

12. **Stub removal.** `internal/analyzer` shipped three `"not implemented"`
    functions and `AnalyzeVideo` was never called, so `movie_versions` video
    columns and the `video_streams` table were never populated. `metadata` had a
    fake `OMDB.Details`. All replaced with real implementations or deleted.

13. **15 `DEBUG` `Fprintf(os.Stderr, …)` calls** were left in the scanner hot path;
    removed in favour of structured logging.

## Verification

- `go build ./...` clean, `go vet ./...` clean.
- 10 packages, 18 test files, ~8.4k lines of tests, ~250 test cases.
- `go test -race` clean on `api/v1`, `llm`, `db`, `scanner`.
- Live SMB proof: ffprobe analysed a real 8.3 GB MKV
  (`Гагарин.Первый.в.космосе.2013.BDRip.1080p.Rus.mkv`):
  matroska, 6490.8 s, 1080p WEBRip (86), h264 High 1920x1080, ac3 5.1 `rus`.

## Known watch items

- `TestSimklClient_SearchMovie_Success` failed once in a full `./...` run and has
  not reproduced in 4 subsequent runs (including under `-race`). No shared
  package-level state and no `t.Parallel`, so the cause is not obvious. Watch for
  recurrence rather than guessing at a fix.

## Decisions made autonomously

- Scan depth: analyse **every** video (operator decision). The previous 500 MB
  guard is gone because analysis and frames now stream over HTTP Range.
- Git history intentionally **not** rewritten (operator decision). Credentials that
  leaked into history must be rotated by the operator; the tracked tree is clean.
- `assets/`, `data/`, `bin/`, `config.yaml`, `llm.yaml`, `fcm`, `tmp_*/` are
  git-ignored. `catalog-scan` is hand-written source and stays versioned.
- Empty leftover dirs (`internal/search`, `internal/validation`, `internal/api`
  root) removed — they contained no files.
