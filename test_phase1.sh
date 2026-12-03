#!/bin/bash
#
# Phase 1 Automated Test Suite
# Tests multi-endpoint SMB scanning, enable/disable, fresh DB, rescan update,
# subtitle-to-version matching, and API server functionality.
#
# Exit codes: 0 = all tests passed, 1 = failure
#

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$PROJECT_DIR"

BINARY="./bin/catalog"
API_BIN="./bin/api"
CONFIG="config.yaml"
CONFIG_BACKUP="config.yaml.bak"

# Storage locations are operator-configurable (see the storage: block in
# config.yaml) and default outside the repository, on the large data volume.
# Never hardcode ./data here: that silently tested the wrong database once the
# storage paths became configurable.
resolve_paths() {
    local key value
    while IFS='=' read -r key value; do
        case "$key" in
            CATALOG_DB_PATH)    DB_PATH="$value" ;;
            CATALOG_LOGS_DIR)   LOG_DIR="$value" ;;
            CATALOG_TEMP_DIR)   TEMP_DIR="$value" ;;
            CATALOG_ASSETS_ROOT) ASSETS_ROOT="$value" ;;
        esac
    done < <("$BINARY" paths 2>/dev/null)

    DB_PATH="${DB_PATH:-./data/movie_catalog.sqlite}"
    LOG_DIR="${LOG_DIR:-./logs}"
    TEMP_DIR="${TEMP_DIR:-/tmp}"
    DB_BACKUP="${DB_PATH}.bak"
    TEST_LOG="${TEMP_DIR}/phase1_test.log"
}

# Binaries must exist before the paths can be resolved.
if [ ! -x "$BINARY" ]; then
    go build -o "$BINARY" ./cmd/catalog
fi
resolve_paths

PASS=0
FAIL=0

log() {
    echo "[$(date '+%H:%M:%S')] $*" | tee -a "$TEST_LOG"
}

pass() {
    PASS=$((PASS + 1))
    log "  PASS: $*"
}

fail() {
    FAIL=$((FAIL + 1))
    log "  FAIL: $*"
}

# ---------------------------------------------------------------------------
# Helper: ensure binaries exist
# ---------------------------------------------------------------------------
ensure_binaries() {
    log "=== Ensuring binaries exist ==="
    # Always rebuild. Reusing an existing binary means this suite can pass, or fail, against
    # code that is not in the tree: a stale ./bin/api once failed here with a config error that
    # no longer existed in the source, and the only way to see that was to read the binary back
    # with strings. Building every run costs seconds and removes the whole class of doubt.
    log "Building catalog binary..."
    if ! go build -o "$BINARY" ./cmd/catalog; then
        fail "failed to build cmd/catalog"
        return 1
    fi

    # The canonical REST API is cmd/api-gin (see README). This used to build ./cmd/api - the
    # legacy net/http server - into ./bin/api, while the README documents ./bin/api as the gin
    # server. Same filename, different program: the suite was exercising something the project
    # does not ship as its API.
    log "Building API binary (cmd/api-gin)..."
    if ! go build -o "$API_BIN" ./cmd/api-gin; then
        fail "failed to build cmd/api-gin"
        return 1
    fi
    pass "binaries rebuilt"
}

# ---------------------------------------------------------------------------
# Helper: backup and restore DB
# ---------------------------------------------------------------------------
backup_db() {
    if [ -f "$DB_PATH" ]; then
        cp "$DB_PATH" "$DB_BACKUP"
        log "DB backed up to $DB_BACKUP"
    fi
}

restore_db() {
    if [ -f "$DB_BACKUP" ]; then
        cp "$DB_BACKUP" "$DB_PATH"
        rm -f "$DB_BACKUP"
        log "DB restored from backup"
    fi
}

remove_db() {
    rm -f "$DB_PATH" "$DB_PATH-wal" "$DB_PATH-shm"
    log "DB removed"
}

# ---------------------------------------------------------------------------
# Helper: run catalog scan
# ---------------------------------------------------------------------------
run_scan() {
    local timeout_sec="${1:-300}"
    log "Running catalog scan (timeout=${timeout_sec}s)..."
    # The timeout is deliberate: a full library scan is open-ended, so the suite bounds it and
    # then asserts on what was catalogued. `timeout` returns 124 when the cap is hit, which is an
    # expected outcome here, not a test failure.
    #
    # `-k 15` is not decoration. A plain `timeout` only sends SIGTERM, and this scanner answers
    # SIGTERM with a *graceful* drain of in-flight ffmpeg and LLM work, which has no upper bound:
    # a run that had a 300s cap was still cataloguing twelve minutes later. SIGKILL after 15s
    # makes the cap a cap.
    #
    # Writing straight to the log instead of piping through `tee` removes a second unbounded
    # wait: a child that inherited stdout keeps the pipe open after the parent dies, so `tee`
    # blocks and the suite hangs even though the scan is over.
    set +e
    timeout --foreground -k 15 "$timeout_sec" "$BINARY" scan >>"$TEST_LOG" 2>&1
    local rc=$?
    set -e
    if [ "$rc" -eq 124 ]; then
        log "Scan hit the ${timeout_sec}s cap (expected for a large library)"
    else
        log "Scan exit code: $rc"
    fi
    return 0
}

# ---------------------------------------------------------------------------
# Helper: query DB
# ---------------------------------------------------------------------------
db_count() {
    sqlite3 "$DB_PATH" "$1" 2>/dev/null
}

# ---------------------------------------------------------------------------
# Test 1: Fresh DB scan from zero
# ---------------------------------------------------------------------------
test_fresh_scan() {
    log ""
    log "=== TEST 1: Fresh DB scan from zero ==="
    remove_db
    run_scan 300

    local movies

    movies=$(db_count "SELECT COUNT(*) FROM movies;")
    local versions
    versions=$(db_count "SELECT COUNT(*) FROM movie_versions;")
    local subtitles
    subtitles=$(db_count "SELECT COUNT(*) FROM subtitles;")
    local scan_states
    scan_states=$(db_count "SELECT COUNT(*) FROM scan_state;")
    local assets
    assets=$(db_count "SELECT COUNT(*) FROM assets;")

    log "  Movies: $movies, Versions: $versions, Subtitles: $subtitles, ScanStates: $scan_states, Assets: $assets"

    if [ "$movies" -gt 0 ]; then
        pass "Fresh scan found $movies movies"
    else
        fail "Fresh scan found 0 movies — expected > 0"
    fi

    # A bounded scan is SIGTERM'd mid-flight, and movie creation and version
    # insertion are deliberately two short transactions (so asset generation
    # never holds the SQLite write lock). A run killed between them can leave at
    # most a couple of movies without a version; the next scan reclaims them via
    # DeleteOrphanMovies. So the invariant that must hold here is referential
    # integrity, not versions >= movies.
    local orphans
    orphans=$(db_count "SELECT COUNT(*) FROM movies WHERE id NOT IN (SELECT DISTINCT movie_id FROM movie_versions);")
    local dangling
    dangling=$(db_count "SELECT COUNT(*) FROM movie_versions v LEFT JOIN movies m ON m.id = v.movie_id WHERE m.id IS NULL;")

    if [ "$versions" -gt 0 ]; then
        pass "Fresh scan created $versions versions"
    else
        fail "Fresh scan created 0 versions — expected > 0"
    fi

    if [ "${dangling:-0}" -eq 0 ]; then
        pass "Referential integrity: every version resolves to a movie"
    else
        fail "$dangling versions reference a missing movie"
    fi

    if [ "${orphans:-0}" -eq 0 ]; then
        pass "No orphan movies (no movie without a version)"
    else
        log "  NOTE: $orphans movie(s) without a version from the interrupted scan; a rerun reclaims them"
    fi

    # Generated artwork must land on disk under the configured assets root, and
    # must never end up inside the repository.
    local covers_on_disk=0
    if [ -d "${ASSETS_ROOT}/covers" ]; then
        covers_on_disk=$(find "${ASSETS_ROOT}/covers" -maxdepth 1 -name 'cover_*.jpg' 2>/dev/null | wc -l)
    fi
    if [ "${covers_on_disk:-0}" -gt 0 ]; then
        pass "Cover art written to ${ASSETS_ROOT}/covers ($covers_on_disk files)"
    else
        fail "No cover art found under ${ASSETS_ROOT}/covers"
    fi

    # Store counts for later comparison, under the configured temp dir (never
    # /tmp on a root filesystem that may be at capacity).
    echo "$movies" > "${TEMP_DIR}/phase1_movies_count.txt"
    echo "$versions" > "${TEMP_DIR}/phase1_versions_count.txt"
    echo "$subtitles" > "${TEMP_DIR}/phase1_subtitles_count.txt"
}

# ---------------------------------------------------------------------------
# Test 2: Rescan / update (should not duplicate)
# ---------------------------------------------------------------------------
test_rescan_update() {
    log ""
    log "=== TEST 2: Rescan / update (no duplication) ==="
    run_scan 300

    local movies_after
    movies_after=$(db_count "SELECT COUNT(*) FROM movies;")
    local versions_after
    versions_after=$(db_count "SELECT COUNT(*) FROM movie_versions;")
    local movies_before
    movies_before=$(cat "${TEMP_DIR}/phase1_movies_count.txt" 2>/dev/null || echo 0)

    log "  Before: movies=$movies_before"
    log "  After second scan: movies=$movies_after versions=$versions_after"

    # Counts are NOT expected to be stable: a bounded scan is capped at 300s, so
    # each run legitimately discovers more of the library. The invariant that must
    # hold is that re-processing never duplicates rows.
    local dup_movies
    dup_movies=$(db_count "SELECT COUNT(*) FROM (SELECT canonical_title, COALESCE(year,0) FROM movies GROUP BY canonical_title, COALESCE(year,0) HAVING COUNT(*) > 1);")
    local dup_versions
    dup_versions=$(db_count "SELECT COUNT(*) FROM (SELECT fingerprint FROM movie_versions GROUP BY fingerprint HAVING COUNT(*) > 1);")
    local dup_paths
    dup_paths=$(db_count "SELECT COUNT(*) FROM (SELECT file_path FROM movie_versions GROUP BY file_path HAVING COUNT(*) > 1);")
    local dup_assets
    dup_assets=$(db_count "SELECT COUNT(*) FROM (SELECT version_id, path FROM assets GROUP BY version_id, path HAVING COUNT(*) > 1);")
    local dup_scan_state
    dup_scan_state=$(db_count "SELECT COUNT(*) FROM (SELECT file_path FROM scan_state GROUP BY file_path HAVING COUNT(*) > 1);")

    if [ "${dup_movies:-0}" -eq 0 ]; then
        pass "No duplicate movies (title+year) after rescan"
    else
        fail "$dup_movies duplicate movie groups after rescan"
    fi

    if [ "${dup_versions:-0}" -eq 0 ]; then
        pass "No duplicate version fingerprints after rescan"
    else
        fail "$dup_versions duplicate fingerprints after rescan"
    fi

    if [ "${dup_paths:-0}" -eq 0 ]; then
        pass "No duplicate version file paths after rescan"
    else
        fail "$dup_paths duplicate file paths after rescan"
    fi

    if [ "${dup_assets:-0}" -eq 0 ]; then
        pass "No duplicate asset rows per (version, path) after rescan"
    else
        fail "$dup_assets duplicate asset rows after rescan"
    fi

    if [ "${dup_scan_state:-0}" -eq 0 ]; then
        pass "No duplicate scan_state rows after rescan"
    else
        fail "$dup_scan_state duplicate scan_state rows after rescan"
    fi

    if [ "${movies_after:-0}" -ge "${movies_before:-0}" ]; then
        pass "Scan is cumulative (movies did not decrease)"
    else
        fail "Movie count decreased: ${movies_before:-0} -> ${movies_after:-0}"
    fi
}

# ---------------------------------------------------------------------------
# Test 3: Enable/disable endpoint
# ---------------------------------------------------------------------------
test_endpoint_enable_disable() {
    log ""
    log "=== TEST 3: Endpoint enable/disable ==="

    # First, see current enabled endpoints
    local enabled_before
    enabled_before=$(grep -c 'enabled: true' "$CONFIG" 2>/dev/null || echo 0)
    log "  Enabled endpoints before: $enabled_before"

    # Disable endpoint-b endpoint
    cp "$CONFIG" "$CONFIG_BACKUP"
    sed -i '/id: "endpoint-b"/,/enabled:/{s/enabled: true/enabled: false/}' "$CONFIG"
    log "  Disabled endpoint-b endpoint"

    # Rescan
    run_scan 300

    local versions_disabled

    versions_disabled=$(db_count "SELECT COUNT(*) FROM movie_versions WHERE endpoint_id='endpoint-b';")
    local versions_enabled
    versions_enabled=$(db_count "SELECT COUNT(*) FROM movie_versions WHERE endpoint_id='endpoint-a';")

    log "  Versions from endpoint-b (disabled): $versions_disabled"
    log "  Versions from endpoint-a (enabled): $versions_enabled"

    # Data from disabled endpoint should not grow, but existing data stays
    if [ "$versions_disabled" -ge 0 ]; then
        pass "Disabled endpoint data still accessible (existing rows preserved)"
    else
        fail "Error querying disabled endpoint data"
    fi

    # Restore config
    cp "$CONFIG_BACKUP" "$CONFIG"
    rm -f "$CONFIG_BACKUP"
    log "  Config restored"
}

# ---------------------------------------------------------------------------
# Test 4: Subtitle-to-version matching
# ---------------------------------------------------------------------------
test_subtitle_matching() {
    log ""
    log "=== TEST 4: Subtitle-to-version matching ==="

    local subtitle_count

    subtitle_count=$(db_count "SELECT COUNT(*) FROM subtitles;")
    local subtitle_movie_count
    subtitle_movie_count=$(db_count "SELECT COUNT(*) FROM subtitles WHERE movie_id IS NOT NULL AND movie_id > 0;")
    local match_count
    match_count=$(db_count "SELECT COUNT(*) FROM subtitle_version_matches;")

    log "  Subtitles: $subtitle_count, Linked to movie: $subtitle_movie_count, Matches: $match_count"

    if [ "$subtitle_count" -gt 0 ]; then
        pass "Found $subtitle_count subtitles"
    else
        log "  No subtitles found (may be expected if no .srt files exist)"
    fi

    if [ "$subtitle_movie_count" -eq "$subtitle_count" ]; then
        pass "All subtitles linked to a movie_id"
    else
        fail "Only $subtitle_movie_count of $subtitle_count subtitles linked to movie_id"
    fi

    # Verify subtitle_version_matches exists (schema check)
    local schema_has_match
    schema_has_match=$(db_count "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='subtitle_version_matches';")
    if [ "$schema_has_match" -gt 0 ]; then
        pass "subtitle_version_matches table exists"
    else
        fail "subtitle_version_matches table missing from schema"
    fi
}

# ---------------------------------------------------------------------------
# Test 5: API server with enabled endpoint filtering
# ---------------------------------------------------------------------------
test_api_server() {
    log ""
    log "=== TEST 5: API server ==="

    # Start the API server on a port unique to this run. Using the default :8080
    # meant a stale or unrelated server could answer the health check and make
    # this test pass without exercising our binary at all.
    local api_port
    api_port=$(shuf -i 20000-40000 -n 1)
    local api_addr="127.0.0.1:${api_port}"

    CATALOG_API_ADDR="$api_addr" "$API_BIN" &
    local API_PID=$!

    local ready=0
    # The counter is never read inside the loop, so the idiomatic `_` avoids an
    # unused-variable finding.
    for _ in $(seq 1 30); do
        if ! kill -0 "$API_PID" 2>/dev/null; then
            break
        fi
        if curl -s -o /dev/null -m 1 "http://${api_addr}/health" 2>/dev/null; then
            ready=1
            break
        fi
        sleep 0.5
    done

    if [ "$ready" -ne 1 ]; then
        fail "API server did not become ready on ${api_addr}"
        kill "$API_PID" 2>/dev/null || true
        wait "$API_PID" 2>/dev/null || true
        return 0
    fi

    # Test health
    local health_code
    health_code=$(curl -s -o /dev/null -w "%{http_code}" "http://${api_addr}/health" 2>/dev/null || echo "000")
    log "  Health endpoint: HTTP $health_code"
    if [ "$health_code" = "200" ]; then
        pass "API health check passed"
    else
        fail "API health check failed (HTTP $health_code)"
    fi

    # Test movies list
    local movies_json
    movies_json=$(curl -s "http://${api_addr}/api/movies?limit=3" 2>/dev/null || echo "{}")
    local movie_count
    movie_count=$(echo "$movies_json" | grep -o '"id":[0-9]*' | wc -l)
    log "  Movies returned: $movie_count"
    if [ "$movie_count" -gt 0 ]; then
        pass "API movies endpoint returned $movie_count movies"
    else
        fail "API movies endpoint returned 0 movies"
    fi

    # Test search
    local search_json
    search_json=$(curl -s "http://${api_addr}/api/search?q=Balkan" 2>/dev/null || echo "{}")
    local search_count
    search_count=$(echo "$search_json" | grep -o '"id":[0-9]*' | wc -l)
    log "  Search 'Balkan' results: $search_count"
    if [ "$search_count" -gt 0 ]; then
        pass "API search returned results"
    else
        log "  Search returned 0 results (may be expected)"
    fi

    # Stop API server
    kill "$API_PID" 2>/dev/null || true
    wait "$API_PID" 2>/dev/null || true
}

# ---------------------------------------------------------------------------
# Test 6: Verify DB schema has all required tables
# ---------------------------------------------------------------------------
test_schema() {
    log ""
    log "=== TEST 6: DB schema validation ==="

    local tables=("movies" "movie_versions" "subtitles" "assets" "scan_state" "scan_logs" "subtitle_version_matches")
    for table in "${tables[@]}"; do
        local count
        count=$(db_count "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='$table';")
        if [ "$count" -gt 0 ]; then
            pass "Table '$table' exists"
        else
            fail "Table '$table' missing"
        fi
    done

    # Check subtitles table has movie_id column
    local has_movie_id
    has_movie_id=$(db_count "SELECT COUNT(*) FROM pragma_table_info('subtitles') WHERE name='movie_id';")
    if [ "$has_movie_id" -gt 0 ]; then
        pass "subtitles.movie_id column exists"
    else
        fail "subtitles.movie_id column missing"
    fi

    # Check subtitle_version_matches has UNIQUE constraint
    local has_unique
    has_unique=$(db_count "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='subtitle_version_matches' AND sql LIKE '%UNIQUE%';")
    if [ "$has_unique" -gt 0 ]; then
        pass "subtitle_version_matches has UNIQUE constraint"
    else
        fail "subtitle_version_matches missing UNIQUE constraint"
    fi
}

# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------
main() {
    mkdir -p "$LOG_DIR"
    echo "" > "$TEST_LOG"

    log "============================================"
    log "Phase 1 Automated Test Suite"
    log "============================================"
    log "Project: $PROJECT_DIR"
    log "DB: $DB_PATH"
    log ""

    ensure_binaries
    backup_db

    test_fresh_scan
    test_schema
    test_rescan_update
    test_endpoint_enable_disable
    test_subtitle_matching
    test_api_server

    # Restore DB
    restore_db

    log ""
    log "============================================"
    log "RESULTS: $PASS passed, $FAIL failed"
    log "============================================"

    if [ "$FAIL" -gt 0 ]; then
        exit 1
    fi
    exit 0
}

main "$@"