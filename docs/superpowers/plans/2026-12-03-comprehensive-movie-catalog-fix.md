# Comprehensive Movie Catalog Fix — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Complete rewrite of the movie catalog enrichment pipeline to achieve 100% metadata completeness for every movie and version, with zero unknown/null/empty/zero values. Includes new Gin Gonic HTTP/3 API with Brotli compression.

**Architecture:** 8-stage pipeline: Filename Parsing → Video Analysis → Multi-Source Enrichment (TMDB/OMDB/Fanart.tv) → Cover Download → Subtitle Analysis → LLM Disambiguation → Web Search Fallback → Validation & Persistence. New REST API layer with Gin Gonic, HTTP/3 (QUIC), Brotli.

**Tech Stack:** Go 1.26, Gin Gonic, go-smb2, modernc.org/sqlite, ffprobe, TMDB/OMDB/Fanart.tv/Bing/Google APIs, OpenAI/Anthropic/Google/Ollama LLM chain

**Spec:** `docs/superpowers/specs/2026-12-03-comprehensive-movie-catalog-fix-design.md`

## Global Constraints

- Root paths: `smb://synology4.local/data18/Филмови` + `smb://synology2.local/data/Филмови` (Cyrillic)
- Credentials: `reader` / `WhiteSnake8587` (read-only)
- All Go code; bash wrapper `catalog-scan`
- SQLite with WAL mode, single writer
- Git-versioned assets under `assets/` with naming `cover_{movie_id}.jpg`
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

---

### Task 1: Filename Parser (`internal/parser/filename_parser.go`)

**Files:**
- Create: `internal/parser/filename_parser.go`
- Create: `internal/parser/filename_parser_test.go`
- Modify: `internal/scanner/scanner.go` (import + call)

**Interfaces:**
- Consumes: raw filename (string), directory path (string)
- Produces: `ParsedFilename` struct with all fields populated

```go
type ParsedFilename struct {
    Title           string
    Year            int
    Confidence      float64
    QualityHint     string
    SourceHint      string
    CodecHint       string
    AudioHint       string
    EditionHint     string
    Part            int
    ReleaseGroup    string
    IsTV            bool
    Season          int
    Episode         int
    RawParts        []string
}
```

- [ ] **Step 1: Write failing tests** (200+ cases in `filename_parser_test.go`)

```go
func TestParseFilename(t *testing.T) {
    cases := []struct {
        name     string
        input    string
        dir      string
        expected ParsedFilename
    }{
        {"YTS 1080p", "The.Gate.1987.1080p.BluRay.x264-[YTS.AG].mp4", "Филмови/Страни/The Gate", ParsedFilename{Title:"The Gate", Year:1987, Confidence:0.95, QualityHint:"1080p", SourceHint:"BluRay", CodecHint:"x264", ReleaseGroup:"YTS"}},
        {"GalaxyRG WEB-DL", "Rebel.Moon.Part.One.2023.1080p.NF.WEBRip.DD5.1.x264-GalaxyRG.mkv", "Филмови/Страни/Rebel Moon", ParsedFilename{Title:"Rebel Moon Part One", Year:2023, Confidence:0.95, QualityHint:"1080p", SourceHint:"WEB-DL", CodecHint:"x264", AudioHint:"DD5.1", ReleaseGroup:"GalaxyRG"}},
        {"Cyrillic title", "Гагарин.Первый.в.космосе.2013.BDRip.1080p.Rus.mkv", "Филмови/Домаћи/Гагарин (2013) [1080]", ParsedFilename{Title:"Гагарин Первый в космосе", Year:2013, Confidence:0.9, QualityHint:"1080p", SourceHint:"BluRay", ReleaseGroup:""}},
        {"Multi-part", "Movie.Name.2020.Part.1.1080p.BluRay.x264-GROUP.mkv", "", ParsedFilename{Title:"Movie Name", Year:2020, Part:1, QualityHint:"1080p", SourceHint:"BluRay", ReleaseGroup:"GROUP"}},
    }
    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            result := ParseFilename(tc.input, tc.dir)
            assert.Equal(t, tc.expected.Title, result.Title)
            assert.Equal(t, tc.expected.Year, result.Year)
            assert.InDelta(t, tc.expected.Confidence, result.Confidence, 0.1)
        })
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/parser -v -run TestParseFilename`
Expected: FAIL — `ParseFilename` not defined

- [ ] **Step 3: Implement `ParseFilename(input, dir string) ParsedFilename` in `internal/parser/filename_parser.go`**

Algorithm: Split by delimiters, remove known tokens (quality, source, codec, audio, edition, release groups), extract year, remaining = title, confidence scoring

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/parser -v -run TestParseFilename`
Expected: PASS (all 200+ cases)

- [ ] **Step 5: Commit**

```bash
git add internal/parser/
git commit -m "feat: add filename parser with 200+ test cases"
```

---

### Task 2: Video Analyzer (`internal/analyzer/video_analyzer.go`)

**Files:**
- Create: `internal/analyzer/video_analyzer.go`
- Create: `internal/analyzer/video_analyzer_test.go`
- Modify: `internal/scanner/scanner.go` (import + call)

**Interfaces:**
- Consumes: SMB share, file path (string)
- Produces: `VideoAnalysis` struct with all streams

```go
type VideoAnalysis struct {
    FormatName      string
    FormatLongName  string
    DurationSeconds float64
    OverallBitrate  int64
    SizeBytes       int64
    VideoStream     *StreamInfo
    AudioStreams    []StreamInfo
    SubtitleStreams []StreamInfo
    QualityLabel    string
    QualityScore    int
    HDRType         string
    HasHDR          bool
}
```

- [ ] **Step 1: Write failing tests** (`video_analyzer_test.go`)

```go
func TestAnalyzeVideo(t *testing.T) {
    // Mock ffprobe JSON output for known files
    // Test: 4K HDR HEVC, 1080p BluRay AVC, 720p WEBRip
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/analyzer -v -run TestAnalyzeVideo`
Expected: FAIL — `AnalyzeVideo` not defined

- [ ] **Step 3: Implement `AnalyzeVideo(share *smb2.Share, filePath string) (*VideoAnalysis, error)` in `internal/analyzer/video_analyzer.go`**

Use `ffprobe -v quiet -print_format json -show_streams -show_format` via SMB read pipe; parse JSON; compute quality score/label per algorithm in spec

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/analyzer -v -run TestAnalyzeVideo`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/analyzer/
git commit -m "feat: add video analyzer with ffprobe integration"
```

---

### Task 3: Quality Calculator (`internal/analyzer/quality.go`)

**Files:**
- Create: `internal/analyzer/quality.go`
- Create: `internal/analyzer/quality_test.go`

**Interfaces:**
- Consumes: `VideoAnalysis`, `ParsedFilename` (source hint)
- Produces: `qualityLabel string`, `qualityScore int`

- [ ] **Step 1: Write failing tests** with known files and expected scores

```go
func TestCalculateQuality(t *testing.T) {
    cases := []struct{
        name string
        v    VideoAnalysis
        hint ParsedFilename
        label string
        minScore int
    }{
        {"4K Remux HDR", VideoAnalysis{VideoStream:&StreamInfo{Width:3840,Height:2160,CodecName:"hevc",HDRType:"HDR10"}, AudioStreams:[]StreamInfo{{CodecName:"truehd",Channels:8}}}, ParsedFilename{SourceHint:"BluRay"}, "4K Remux HDR", 150},
    }
    // ...
}
```

- [ ] **Step 2-5:** Implement, test, commit

---

### Task 4: TMDB Provider Enhancement (`internal/metadata/tmdb.go`)

**Files:**
- Modify: `internal/metadata/metadata.go` (split into multiple files)
- Create: `internal/metadata/tmdb.go`
- Create: `internal/metadata/tmdb_test.go`

**Interfaces:**
- Consumes: clean title, year, TMDB config
- Produces: complete `Movie` with ALL fields

**Required additions to `Movie` struct:**
```go
type Movie struct {
    // ... existing fields ...
    OriginalTitle      string
    AlternativeTitles  []string
    Tagline            string
    OriginCountry      []string
    Keywords           []string
    Cast               []CastMember
    Crew               []CrewMember
    ScoreTMDb          float64
    ScoreMetacritic    int
    Certifications     map[string]string
    ReleaseDates       []ReleaseDate
    WatchProviders     map[string][]string
    PosterPath         string  // TMDB original URL
    BackdropPath       string  // TMDB original URL
    LogoPath           string  // Fanart.tv
    ClearartPath       string
    DiscartPath        string
    LocalPosterPath    string
    LocalBackdropPath  string
    LocalLogoPath      string
    LocalClearartPath  string
    LocalDiscartPath   string
    EnrichmentStatus   string
    EnrichmentVersion  int
    LastEnrichedAt     string
    EnrichmentSources  []string
}
```

- [ ] **Step 1: Write failing tests** — mock HTTP responses for search, details, credits, images, alt titles, watch providers

- [ ] **Step 2: Run test to verify it fails**

- [ ] **Step 3: Implement all TMDB endpoints** in `tmdb.go`:
  - `Search(title, year)` — with disambiguation
  - `Details(tmdbID)` — full movie details
  - `Credits(tmdbID)` — cast + crew
  - `Images(tmdbID)` — posters, backdrops, logos
  - `AlternativeTitles(tmdbID)` — translations
  - `WatchProviders(tmdbID)` — streaming availability
  - `ReleaseDates(tmdbID)` — certifications per country

- [ ] **Step 4: Run test to verify it passes**

- [ ] **Step 5: Commit**

---

### Task 5: OMDB Provider (`internal/metadata/omdb.go`)

**Files:**
- Create: `internal/metadata/omdb.go`
- Create: `internal/metadata/omdb_test.go`

**Interfaces:**
- Consumes: IMDB ID or title+year
- Produces: `Movie` with Rotten Tomatoes, Metacritic, awards, box office

- [ ] **Step 1-5:** Write tests, implement, test, commit

---

### Task 6: Fanart.tv Provider (`internal/metadata/fanart.go`)

**Files:**
- Create: `internal/metadata/fanart.go`
- Create: `internal/metadata/fanart_test.go`
- Modify: `config.yaml.example`, `internal/config/config.go` (add Fanart config)

**Interfaces:**
- Consumes: TMDB ID, Fanart API key
- Produces: HD logos, clearart, discart, banner URLs

- [ ] **Step 1-5:** Write tests, implement, test, commit

---

### Task 7: Enricher Chain (`internal/metadata/enricher.go`)

**Files:**
- Modify: `internal/metadata/enricher.go`
- Create: `internal/metadata/enricher_test.go`

**Interfaces:**
- Consumes: `ParsedFilename`, `VideoAnalysis`
- Produces: Complete validated `Movie` or error

**Logic:**
```go
func (e *Enricher) Enrich(parsed ParsedFilename, analysis *VideoAnalysis) (*Movie, error) {
    // 1. TMDB Search → get TMDB ID (disambiguate if multiple)
    // 2. TMDB Details → all basic fields
    // 3. TMDB Credits → cast/crew
    // 4. TMDB Images → poster/backdrop at original
    // 5. TMDB Alternative Titles → translations
    // 6. TMDB Watch Providers → streaming
    // 7. TMDB Release Dates → certifications
    // 8. OMDB (by IMDB ID) → RT/Metacritic scores
    // 9. Fanart.tv → logos/clearart/discart
    // 10. Validate ALL required fields
    // 11. If any missing AND confidence < 0.85 → LLM disambiguation
    // 12. If still missing cover → Web Search fallback
    // 13. Return complete Movie
}
```

- [ ] **Step 1-5:** Write tests, implement, test, commit

---

### Task 8: Cover Downloader (`internal/assets/cover_downloader.go`)

**Files:**
- Modify: `internal/assets/assets.go` (split cover logic)
- Create: `internal/assets/cover_downloader.go`
- Create: `internal/assets/cover_downloader_test.go`

**Interfaces:**
- Consumes: `Movie` (with all artwork URLs), movieID
- Produces: Local file paths for all art types

**Requirements:**
- ALWAYS download at TMDB `original` size
- Naming: `cover_{movie_id}.jpg`, `backdrop_{movie_id}.jpg`, `logo_{movie_id}.png`, `clearart_{movie_id}.png`, `discart_{movie_id}.png`
- Thumbnails: `thumb_{movie_id}_{size}.jpg` (low:180p, mid:360p, high:720p, full:1080p)
- Validation: dimensions, file size > 10KB, perceptual hash dedup
- Multi-source: TMDB → Fanart.tv → Web Search (Bing/Google/DuckDuckGo)

- [ ] **Step 1-5:** Write tests, implement, test, commit

---

### Task 9: Subtitle Analyzer (`internal/analyzer/subtitle_analyzer.go`)

**Files:**
- Create: `internal/analyzer/subtitle_analyzer.go`
- Create: `internal/analyzer/subtitle_analyzer_test.go`

**Interfaces:**
- Consumes: SMB share, subtitle paths (external), video streams (internal)
- Produces: Analyzed subtitles with language, format, quality, confidence

**Features:**
- Parse SRT, ASS/SSA, VTT, SUB, IDX/SUB, PGS/SUP
- Language detection: filename + content sampling (fastText/CLD3)
- OCR for PGS/SUP (Tesseract)
- Internal subtitle streams from ffprobe

- [ ] **Step 1-5:** Write tests, implement, test, commit

---

### Task 10: Database Schema Migration

**Files:**
- Modify: `internal/db/schema.go` (ALTER TABLE + new tables)
- Modify: `internal/db/queries.go` (new types + CRUD)
- Create: `internal/db/migration_test.go`

**Schema Changes (from spec):**
- `movies` table: +25 columns
- `movie_versions` table: +18 columns
- New `video_streams` table
- Enhanced `subtitle_version_matches`: +5 columns

- [ ] **Step 1: Write migration test** — verify schema applies to fresh + existing DB

```go
func TestMigrate(t *testing.T) {
    // Fresh DB
    // Existing DB (pre-migration)
    // Verify all columns/tables exist
}
```

- [ ] **Step 2: Run test to verify it fails** (missing columns)

- [ ] **Step 3: Implement `Migrate()` with ALTER TABLE + new tables** in `schema.go`

```go
func Migrate(db *sql.DB) error {
    if _, err := db.Exec(Schema); err != nil { return err }
    // Add missing columns to movies
    for _, col := range movieColumns { addColumnIfMissing(db, "movies", col) }
    // Add missing columns to movie_versions
    for _, col := range versionColumns { addColumnIfMissing(db, "movie_versions", col) }
    // Add missing columns to subtitle_version_matches
    for _, col := range matchColumns { addColumnIfMissing(db, "subtitle_version_matches", col) }
    // Create video_streams table
    if _, err := db.Exec(videoStreamsSchema); err != nil { return err }
    return nil
}
```

- [ ] **Step 4: Run test to verify it passes**

- [ ] **Step 5: Commit**

---

### Task 11: Validation Layer (`internal/validation/validator.go`)

**Files:**
- Create: `internal/validation/validator.go`
- Create: `internal/validation/validator_test.go`

**Interfaces:**
- Consumes: `Movie`, `VersionRow`
- Produces: error if validation fails

```go
func ValidateMovie(m *Movie) error {
    // All checks from spec
}
func ValidateVersion(v *VersionRow) error {
    // All checks from spec
}
```

- [ ] **Step 1-5:** Write tests, implement, test, commit

---

### Task 12: LLM Disambiguation (`internal/llm/disambiguator.go`)

**Files:**
- Modify: `internal/llm/llm.go` (add disambiguation)
- Create: `internal/llm/disambiguator.go`
- Create: `internal/llm/disambiguator_test.go`
- Modify: `llm.yaml.example`, `llm.yaml` (real API keys)

**Interfaces:**
- Consumes: `ParsedFilename`, `VideoAnalysis`, TMDB candidates (top 5)
- Produces: Confirmed TMDB ID + reasoning

```go
type DisambiguationResult struct {
    TMDBID       int
    Confidence   float64
    Reasoning    string
    Alternatives []int
}
```

- [ ] **Step 1-5:** Write tests, implement provider chain, test, commit

---

### Task 13: Web Search Fallback (`internal/search/cover_search.go`)

**Files:**
- Create: `internal/search/cover_search.go`
- Create: `internal/search/cover_search_test.go`
- Modify: `config.yaml.example` (Bing, Google Search configs)

**Interfaces:**
- Consumes: canonical title, year
- Produces: Validated cover URL at original resolution

**Providers:** Bing Image Search → Google Custom Search → DuckDuckGo

- [ ] **Step 1-5:** Write tests, implement, test, commit

---

### Task 14: Scanner Pipeline Integration (`internal/scanner/scanner.go` rewrite)

**Files:**
- Modify: `internal/scanner/scanner.go` (complete rewrite)

**New Flow:**
```go
func (s *Scanner) processVideoFile(...) error {
    // 1. Parse filename → ParsedFilename
    // 2. Analyze video → VideoAnalysis (ffprobe)
    // 3. Calculate quality → label, score
    // 4. Enrich metadata → complete Movie (with validation)
    // 5. Download covers → local paths
    // 6. Analyze subtitles → external + internal
    // 7. Match subtitles to versions → subtitle_version_matches
    // 8. Store ALL data in transaction (with validation)
}
```

- [ ] **Step 1-5:** Write integration tests, implement, test, commit

---

### Task 15: Gin Gonic HTTP/3 API (`cmd/api-gin/main.go`)

**Files:**
- Create: `cmd/api-gin/main.go`
- Create: `cmd/api-gin/routes.go`
- Create: `cmd/api-gin/handlers.go`
- Create: `cmd/api-gin/middleware.go`
- Create: `cmd/api-gin/docs.go` (OpenAPI/Swagger)
- Create: `cmd/api-gin/config.go`
- Create: `go.mod` updates (gin, quic-go, brotli)

**Features:**
- Gin Gonic framework
- HTTP/3 (QUIC) via quic-go
- Brotli compression middleware
- Full REST endpoints:
  - `GET /api/v1/movies` — paginated, filtered, search
  - `GET /api/v1/movies/{id}` — full movie with versions
  - `GET /api/v1/movies/{id}/versions` — versions list
  - `GET /api/v1/versions/{id}` — version with streams
  - `GET /api/v1/versions/{id}/streams` — video/audio/subtitle streams
  - `GET /api/v1/covers/{movie_id}` — original cover (with resize params)
  - `GET /api/v1/artwork/{movie_id}/{type}` — logo, clearart, discart
  - `GET /api/v1/search` — full-text search
  - `GET /api/v1/stats` — catalog statistics
  - `GET /api/v1/health` — health check
- OpenAPI 3.0 spec at `/docs/swagger.json`
- Swagger UI at `/docs/`
- Rate limiting, CORS, request logging

- [ ] **Step 1: Create project structure and config**

- [ ] **Step 2: Implement middleware** (Brotli, QUIC upgrade, logging, rate limit, CORS)

- [ ] **Step 3: Implement all handlers** with full response types

- [ ] **Step 4: Generate OpenAPI spec** (swaggo/swag)

- [ ] **Step 5: Test all endpoints** with real DB

- [ ] **Step 6: Commit**

---

### Task 16: Automated Test Suite Rewrite (`test_phase1.sh` → `test_phase2.sh`)

**Files:**
- Modify: `test_phase1.sh` → `test_phase2.sh` (complete rewrite)

**Tests:**
```bash
# 1. Fresh DB scan from zero → verify ALL validation rules pass
# 2. Rescan → no duplicates, updated_at changes
# 3. Enable/disable endpoint → filtered results
# 4. API server (Gin) → all endpoints return complete data
# 5. Cover download → all movies have cover at original resolution
# 6. Subtitle matching → subtitle_version_matches > 0
# 7. Quality labels → 0 "Unknown", all scores > 0
# 8. Video streams → all versions have video_codec, audio_tracks JSON
# 9. HTTP/3 + Brotli → verify headers
# 10. OpenAPI spec → valid, all endpoints documented
```

- [ ] **Step 1-5:** Write, test, commit

---

### Task 17: Configuration Updates

**Files:**
- Modify: `config.yaml.example` — add OMDB, Fanart.tv, Bing, Google Search, HTTP/3 API configs
- Modify: `internal/config/config.go` — new structs
- Modify: `llm.yaml.example` — all LLM providers with quality scores
- Create: `config.yaml` template with comments

- [ ] **Step 1-5:** Write, test, commit

---

### Task 18: Documentation

**Files:**
- Create: `docs/api-integration.md` — all providers, endpoints, rate limits
- Create: `docs/schema-migration.md` — ALTER TABLEs, rollback
- Create: `docs/operations.md` — scan commands, monitoring, troubleshooting
- Create: `docs/rest-api.md` — Gin API endpoints, HTTP/3, Brotli
- Create: `docs/architecture.md` — pipeline diagram, data flow
- Create: `docs/testing.md` — unit, integration, automated suite

- [ ] **Step 1-5:** Write, review, commit

---

### Task 19: Full Re-scan & Validation

**Commands:**
```bash
# 1. Backup current DB
cp data/movie_catalog.sqlite data/movie_catalog.sqlite.bak.$(date +%s)

# 2. Remove DB, run fresh scan
rm data/movie_catalog.sqlite*
./catalog scan

# 3. Run validation
sqlite3 data/movie_catalog.sqlite "
SELECT 'movies_total', COUNT(*) FROM movies;
SELECT 'tmdb_id_zero', COUNT(*) FROM movies WHERE tmdb_id = 0;
SELECT 'plot_empty', COUNT(*) FROM movies WHERE plot = '' OR plot IS NULL;
SELECT 'quality_unknown', COUNT(*) FROM movie_versions WHERE quality_label = 'Unknown';
SELECT 'quality_score_zero', COUNT(*) FROM movie_versions WHERE quality_score <= 0;
SELECT 'cover_missing', COUNT(*) FROM movie_versions WHERE cover_path = '';
SELECT 'subtitle_matches', COUNT(*) FROM subtitle_version_matches;
"

# 4. All counts must be 0 except totals and matches
# 5. Run test_phase2.sh → all PASS
# 6. Start Gin API → test all endpoints
# 7. Commit & push
```

- [ ] **Step 1-5:** Execute, verify, commit, push

---

## Execution Handoff

**Plan complete and saved to `docs/superpowers/plans/2026-12-03-comprehensive-movie-catalog-fix.md`. Please review the plan. Which execution approach would you prefer?**

- **Subagent-driven** - A fresh subagent implements each task and a fresh reviewer checks it before the next one starts, then a whole-branch review at the end. Most thorough; costs a fresh context per task and per review.
- **Native** - I implement every task myself in this session, the way this harness runs work, then one fresh reviewer on the most capable model checks the whole branch. Cheapest and fastest; no independent review until the end.

**For this plan I recommend Subagent-driven, because** the 19 tasks have complex interdependencies (each task's interfaces must match exactly), and a shipped mistake (incomplete metadata, broken API) would require full re-scan of 1000+ movies over SMB — expensive and time-consuming. Independent review at each task boundary catches interface mismatches early.