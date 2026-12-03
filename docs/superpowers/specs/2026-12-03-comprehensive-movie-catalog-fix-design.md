# Comprehensive Movie Catalog Fix — Design Document

**Date**: 2026-12-03
**Status**: APPROVED FOR IMPLEMENTATION
**Approach**: Full Rewrite (Complete Redesign)

---

## Intent & Why

The current movie catalog scanner (Phase 1) has **8 critical failures** that prevent it from achieving its stated goal of "every movie fully processed with all properties identified, no unknown/null/empty/zero data":

1. **Filename parser produces garbage** — Release names like "The Gate 1080p BluRay x264 [YTS AG]" become titles with year=0, confidence=0.5
2. **TMDB enrichment fails silently** — Garbage titles return no results; all movies have `tmdb_id=0`, empty plot/language/actors, scores=0.0
3. **No video stream analysis** — No ffprobe extraction of codec, bitrate, resolution, HDR, audio channels, internal subtitles
4. **No audio/subtitle track extraction** — Only external .srt files checked; internal tracks ignored
4. **LLM not functional** — All API keys are placeholders; no disambiguation for ambiguous files
5. **Covers not downloaded** — No TMDB ID → no poster path → almost no covers for the versions
6. **Quality = "1080p" only** — From filename keywords, not actual video analysis
7. **Database schema minimal** — Missing 25+ columns for rich metadata (genres, cast, crew, ratings, streams, etc.)
8. **subtitle_version_matches = 0** — Bug in match recording

This design addresses ALL failures with a complete pipeline redesign.

---

## Goals

- **Every movie** in the catalog has 100% complete metadata: canonical title, year, TMDB ID, IMDB ID, plot, language, actors, IMDB score, Rotten Tomatoes score, Metacritic score, genres, keywords, cast, crew, runtime, certification, poster (original), backdrop (original), logos, clearart, discart
- **Every version** has full stream analysis: video codec/profile/bitrate/resolution/framerate/HDR/color space, all audio tracks (codec/channels/language/title), all subtitle tracks (codec/language/title), container format, duration, overall bitrate, computed quality label + score
- **Every cover** downloaded at TMDB `original` size (2000x3000+), with proper naming `cover_{movie_id}.jpg`, plus thumbnails at multiple sizes
- **Every subtitle** (external + internal) analyzed, language confirmed, matched to versions via many-to-many junction table with confidence scores
- **Zero unknown/null/empty/zero values** — validation at write time, retry with fallbacks until complete
- **LLM disambiguation** for truly ambiguous files (sequential provider chain with real API keys)
- **Web search fallback** for missing covers (Bing/Google/DuckDuckGo)
- **Full automation & testing** — repeatable scan, validation, monitoring

---

## Non-Goals

- TV series episode-level metadata (movies only for Phase 1)
- Transcoding or video processing beyond frame extraction
- Paid API services (only free tiers)
- Real-time scanning (batch/nightly is fine)

---

## Anti-Goals (What Would Make This Fail)

- Keeping any of the 8 critical failures
- Placeholder API keys in production config
- Silent failures that leave fields empty
- Schema that can't hold all required data
- Covers not at `original` resolution
- Quality labels from filename only

---

## Constraints

- **Root paths**: `smb://nas-a.example/<share>/<movies-dir>` + `smb://nas-b.example/<share>/<movies-dir>` (Cyrillic)
- **Credentials**: a per-endpoint read-only account, supplied in configuration
- **All Go code**, bash wrapper `catalog-scan`
- **SQLite** with WAL mode, single writer
- **Locally generated assets** under `assets/` (git-ignored, never committed)
- **Configs git-ignored** with `.example` templates
- **SMB via go-smb2**, parallel workers, root division
- **LLM sequential only**, quality-sorted fallback chain

---

## Approaches Considered

### 1. Full Rewrite (SELECTED)
Complete redesign of enrichment pipeline:
- New filename parser with release-group-aware regex
- ffprobe-based video analyzer (all streams)
- Multi-source metadata enrichment (TMDB → OMDB → Fanart.tv → Web Search)
- LLM disambiguation with real API keys
- Complete DB schema migration
- Validation at every write
- **Trade-off**: Higher upfront effort, but only approach that guarantees "no unknown data"

### 2. Incremental Fixes (REJECTED)
Fix each issue separately. **Rejected because**: Integration gaps between components would leave data incomplete; filename parser fixes won't help if TMDB enrichment still fails; cover downloader won't work without TMDB IDs.

### 3. Minimal Viable Fix (REJECTED)
Only fix filename parser + TMDB + covers. **Rejected because**: Doesn't meet "no unknown/null/empty data" requirement; video/audio/subtitle analysis missing; quality still from filename.

---

## Design — The Complete Pipeline

### Stage 1: Filename Parsing (`internal/parser/filename_parser.go`)

**Input**: Raw filename + directory path
**Output**: `ParsedFilename` struct with confidence

```go
type ParsedFilename struct {
    Title           string   // Clean title: "The Gate"
    Year            int      // 1987
    Confidence      float64  // 0.0-1.0
    QualityHint     string   // "1080p", "4K", "BluRay", "WEB-DL"
    SourceHint      string   // "BluRay", "WEB-DL", "WEBRip", "HDTV", "DVD"
    CodecHint       string   // "x264", "x265", "HEVC", "AV1"
    AudioHint       string   // "DTS-HD", "TrueHD", "AC3", "AAC"
    EditionHint     string   // "Director's Cut", "Extended", "Remastered"
    Part            int      // For multi-part: 1, 2
    ReleaseGroup    string   // "YTS", "GalaxyRG", "EVO", "SPARKS"
    IsTV            bool     // Detected TV series pattern
    Season          int      // If TV
    Episode         int      // If TV
    RawParts        []string // All tokens for debugging
}
```

**Algorithm**:
1. Split by known delimiters (`.`, `_`, `-`, `[`, `]`, `(`, `)`)
2. Identify and remove known tokens: quality (1080p, 4K, 2160p), source (BluRay, WEB-DL, WEBRip, HDTV, DVDRip), codecs (x264, x265, HEVC, AV1), audio (DTS-HD, TrueHD, Atmos, AC3, AAC, DDP), editions, release groups
3. Extract year (4-digit 1900-2100) — prefer from `(YYYY)` or `[YYYY]` or standalone
4. Remaining tokens = title candidate
5. Clean title: normalize spaces, remove trailing junk
6. Confidence scoring based on: year found (0.3), known source (0.2), known codec (0.1), clean title length (0.2), release group recognized (0.1), edition detected (0.1)
7. For Cyrillic titles: preserve Unicode, same logic

**Test Cases**: 200+ filenames covering all naming conventions

---

### Stage 2: Video Stream Analysis (`internal/analyzer/video_analyzer.go`)

**Input**: SMB file path
**Output**: `VideoAnalysis` struct with all stream data

```go
type VideoAnalysis struct {
    // Container
    FormatName       string  // "matroska", "mp4", "avi"
    FormatLongName   string
    DurationSeconds  float64
    OverallBitrate   int64
    SizeBytes        int64

    // Video Stream (primary)
    VideoStream *StreamInfo

    // All Audio Streams
    AudioStreams []StreamInfo

    // All Subtitle Streams
    SubtitleStreams []StreamInfo

    // Computed Quality
    QualityLabel   string // "4K Remux HDR", "1080p BluRay", "1080p WEB-DL", "720p WEBRip"
    QualityScore   int    // 0-200
    HDRType        string // "HDR10", "Dolby Vision", "HLG", ""
    HasHDR         bool
}

type StreamInfo struct {
    Index          int
    CodecName      string  // "h264", "hevc", "vp9", "aac", "truehd", "subrip"
    CodecLongName  string
    Profile        string  // "High", "Main 10", "Main"
    Level          string  // "4.1", "5.1"
    Width          int
    Height         int
    Bitrate        int64
    Framerate      float64
    Channels       int
    ChannelLayout  string  // "5.1(side)", "7.1", "stereo"
    SampleRate     int
    Language       string  // ISO 639-2
    Title          string
    DefaultTrack   bool
    ForcedTrack    bool
    HearingImpaired bool
    // Video-only
    PixFmt         string  // "yuv420p10le", "yuv420p"
    ColorSpace     string  // "bt709", "bt2020nc"
    ColorPrimaries string
    ColorTransfer  string  // "bt709", "smpte2084" (PQ), "arib-std-b67" (HLG)
    // Subtitle-only
    CodecTag       string
}
```

**Implementation**:
- Use `ffprobe -v quiet -print_format json -show_streams -show_format <file>`
- Parse JSON output
- Identify primary video stream (first video stream)
- Identify all audio/subtitle streams
- Detect HDR: color_transfer=smpte2084 → HDR10/Dolby Vision; arib-std-b67 → HLG
- Compute quality score algorithm (see below)

**Quality Score Algorithm**:
```
Base by Resolution:
  4K (3840x2160+) = 100
  1440p = 85
  1080p = 70
  720p = 50
  SD = 30

Codec Bonus:
  AV1 = +15
  HEVC (h265) = +10
  VP9 = +8
  AVC (h264) = +5

HDR Bonus:
  Dolby Vision = +15
  HDR10 = +10
  HLG = +5

Audio Bonus (best track):
  TrueHD/Atmos = +15
  DTS-HD MA = +12
  DTS-HD = +10
  DTS = +8
  AC3/DDP = +5
  AAC = +3

Source Bonus (from filename hint):
  BluRay/Remux = +20
  WEB-DL = +15
  WEBRip = +10
  HDTV = +5
  DVD = +2

Max possible: ~170
```

**Quality Labels** (by score ranges):
- 150+ = "4K Remux HDR" / "4K BluRay"
- 130-149 = "4K WEB-DL" / "1080p Remux"
- 110-129 = "1080p BluRay" / "1080p WEB-DL"
- 90-109 = "1080p WEBRip"
- 70-89 = "720p BluRay" / "720p WEB-DL"
- 50-69 = "720p WEBRip" / "SD BluRay"
- <50 = "SD"

---

### Stage 3: Multi-Source Metadata Enrichment (`internal/metadata/enricher.go`)

**Input**: `ParsedFilename` + `VideoAnalysis` (for disambiguation)
**Output**: Complete `Movie` struct with ALL fields populated

```go
type Movie struct {
    // Core IDs
    TMDBID         int
    IMDBID         string
    TVDBID         int    // if TV

    // Titles
    CanonicalTitle string // Official title
    OriginalTitle  string // Original language title
    AlternativeTitles []string

    // Basic
    Year           int
    ReleaseDate    string // YYYY-MM-DD
    Runtime        int    // minutes
    Plot           string // Full plot
    Tagline        string
    Language       string // ISO 639-1
    OriginCountry  []string

    // Genres & Keywords
    Genres         []string
    Keywords       []string

    // Ratings
    ScoreIMDB      float64 // 0-10
    ScoreRottenTomatoes int  // 0-100
    ScoreMetacritic int     // 0-100
    ScoreTMDb      float64 // 0-10

    // People
    Cast           []CastMember  // Top 15+ with character names
    Crew           []CrewMember  // Directors, writers, producers

    // Artwork (ALL at original resolution)
    PosterPath     string // TMDB original: /xxxx.jpg → https://image.tmdb.org/t/p/original/xxxx.jpg
    BackdropPath   string // TMDB original
    LogoPath       string // Fanart.tv logo (transparent)
    ClearartPath   string // Fanart.tv clearart
    DiscartPath    string // Fanart.tv discart
    // Local paths (after download)
    LocalPosterPath    string
    LocalBackdropPath  string
    LocalLogoPath      string
    LocalClearartPath  string
    LocalDiscartPath   string

    // Release Info
    Certifications map[string]string // country -> rating
    ReleaseDates   []ReleaseDate
    WatchProviders map[string][]string // country -> providers

    // Status
    EnrichmentStatus string // "complete", "partial", "failed"
    EnrichmentVersion int
    LastEnrichedAt   string
    EnrichmentSources []string // Which providers succeeded
}
```

**Enrichment Chain (with validation at each step)**:

```
1. TMDB Search (Bearer token)
   - Query: clean title + year
   - If multiple results → disambiguate using:
     * VideoAnalysis: runtime, year, original language
     * Folder name
     * Release group hints
   - Get TMDB ID

2. TMDB Details (full)
   - Get: all basic fields, genres, keywords, runtime, certifications, release dates
   - Get IMDB ID

3. TMDB Credits
   - Get cast (top 15 with characters) + crew (directors, writers, producers)

4. TMDB Alternative Titles
   - Get translations for matching

5. TMDB Images
   - Get all posters/backdrops/logos/clearart/discart
   - Select highest resolution (original)

6. TMDB Watch Providers
   - Get streaming availability by country

7. OMDB (fallback/enrichment)
   - Query by IMDB ID (if available) or title+year
   - Get: Rotten Tomatoes score, Metacritic score, awards, box office, DVD release, production, website

8. Fanart.tv (artwork)
   - API key required (free personal)
   - Get: HD logos, clearart, discart, banner, thumb
   - All at highest resolution

9. LLM Disambiguation (ONLY if confidence < 0.85 after TMDB)
   - Input: ParsedFilename, VideoAnalysis, TMDB candidates (top 5)
   - Provider chain: OpenAI GPT-4o-mini → Anthropic Claude 3.5 Haiku → Google Gemini 1.5 Flash → Local Ollama
   - Output: Confirmed TMDB ID + reasoning

10. Web Search for Missing Covers (ONLY if TMDB + Fanart.tv have no poster)
    - Query: "{canonical_title} {year} movie poster high resolution"
    - Bing Image Search API (1000 free/mo) → Google Custom Search (100 free/day) → DuckDuckGo
    - Filter: width >= 1500, aspect ratio 0.65-0.75
    - Download, validate, perceptual hash dedup

VALIDATION: After enrichment, verify ALL required fields non-empty.
If any missing → retry with next provider → log failure → mark enrichment_status="partial"
```

---

### Stage 4: Cover/Artwork Download (`internal/assets/cover_downloader.go`)

**Requirements**:
- **ALWAYS** download at TMDB `original` size (typically 2000x3000+ for posters, 4K for backdrops)
- Naming: `cover_{movie_id}.jpg`, `backdrop_{movie_id}.jpg`, `logo_{movie_id}.png`, `clearart_{movie_id}.png`, `discart_{movie_id}.png`
- Thumbnails: `thumb_{movie_id}_{size}.jpg` where size ∈ {low:180p, mid:360p, high:720p, full:1080p}
- Validation: Check dimensions, file size > 10KB, perceptual hash not in DB
- Retry: 3 attempts with exponential backoff
- Concurrent downloads limited (semaphore)

---

### Stage 5: Subtitle Analysis (`internal/analyzer/subtitle_analyzer.go`)

**External Subtitles** (file-based):
- Parse SRT, ASS/SSA, VTT, SUB, IDX/SUB, PGS/SUP
- Extract: language (from filename + content sampling), format, encoding, line count, timing quality
- OCR for image-based (PGS/SUP) using Tesseract
- Language detection: fastText / CLD3 on content sample

**Internal Subtitles** (from ffprobe):
- Extract all subtitle streams with metadata
- For text-based: sample content for language detection
- For image-based (PGS/VOBSub): flag for OCR

**Matching**:
- External → version by filename base + language
- Internal → version by stream index + language
- Many-to-many: one subtitle file can match multiple versions (same movie, different encodes)
- Confidence: filename_match=0.9, language_match=0.7, content_hash=1.0, llm_verified=0.95

---

### Stage 6: Database Schema Migration

**New Columns (movies table)**:
```sql
ALTER TABLE movies ADD COLUMN imdb_id TEXT;           -- already exists
ALTER TABLE movies ADD COLUMN tmdb_id INTEGER;        -- already exists
ALTER TABLE movies ADD COLUMN original_title TEXT;
ALTER TABLE movies ADD COLUMN alternative_titles TEXT; -- JSON
ALTER TABLE movies ADD COLUMN runtime INTEGER;
ALTER TABLE movies ADD COLUMN certification TEXT;
ALTER TABLE movies ADD COLUMN genres TEXT;            -- JSON
ALTER TABLE movies ADD COLUMN keywords TEXT;          -- JSON
ALTER TABLE movies ADD COLUMN cast TEXT;              -- JSON
ALTER TABLE movies ADD COLUMN crew TEXT;              -- JSON
ALTER TABLE movies ADD COLUMN score_imdb REAL;        -- already exists
ALTER TABLE movies ADD COLUMN score_rotten_tomatoes INTEGER; -- already exists
ALTER TABLE movies ADD COLUMN score_metacritic INTEGER;
ALTER TABLE movies ADD COLUMN score_tmdb REAL;
ALTER TABLE movies ADD COLUMN tagline TEXT;
ALTER TABLE movies ADD COLUMN origin_country TEXT;    -- JSON
ALTER TABLE movies ADD COLUMN release_dates TEXT;     -- JSON
ALTER TABLE movies ADD COLUMN watch_providers TEXT;   -- JSON
ALTER TABLE movies ADD COLUMN backdrop_path TEXT;     -- already exists
ALTER TABLE movies ADD COLUMN logo_path TEXT;
ALTER TABLE movies ADD COLUMN clearart_path TEXT;
ALTER TABLE movies ADD COLUMN discart_path TEXT;
ALTER TABLE movies ADD COLUMN local_poster_path TEXT;
ALTER TABLE movies ADD COLUMN local_backdrop_path TEXT;
ALTER TABLE movies ADD COLUMN local_logo_path TEXT;
ALTER TABLE movies ADD COLUMN local_clearart_path TEXT;
ALTER TABLE movies ADD COLUMN local_discart_path TEXT;
ALTER TABLE movies ADD COLUMN enrichment_status TEXT DEFAULT 'pending';
ALTER TABLE movies ADD COLUMN enrichment_version INTEGER DEFAULT 1;
ALTER TABLE movies ADD COLUMN last_enriched_at TEXT;
ALTER TABLE movies ADD COLUMN enrichment_sources TEXT; -- JSON
```

**New Columns (movie_versions table)**:
```sql
ALTER TABLE movie_versions ADD COLUMN video_codec TEXT;
ALTER TABLE movie_versions ADD COLUMN video_profile TEXT;
ALTER TABLE movie_versions ADD COLUMN video_bitrate INTEGER;
ALTER TABLE movie_versions ADD COLUMN video_framerate REAL;
ALTER TABLE movie_versions ADD COLUMN video_resolution TEXT;
ALTER TABLE movie_versions ADD COLUMN video_hdr TEXT;
ALTER TABLE movie_versions ADD COLUMN video_colorspace TEXT;
ALTER TABLE movie_versions ADD COLUMN video_chroma TEXT;
ALTER TABLE movie_versions ADD COLUMN audio_tracks TEXT;      -- JSON
ALTER TABLE movie_versions ADD COLUMN subtitle_tracks TEXT;   -- JSON
ALTER TABLE movie_versions ADD COLUMN chapters TEXT;          -- JSON
ALTER TABLE movie_versions ADD COLUMN container_format TEXT;
ALTER TABLE movie_versions ADD COLUMN overall_bitrate INTEGER;
ALTER TABLE movie_versions ADD COLUMN duration_seconds REAL;
ALTER TABLE movie_versions ADD COLUMN quality_label TEXT;
ALTER TABLE movie_versions ADD COLUMN quality_score INTEGER;
ALTER TABLE movie_versions ADD COLUMN analysis_version INTEGER DEFAULT 1;
ALTER TABLE movie_versions ADD COLUMN analyzed_at TEXT;
```

**New Table: video_streams**:
```sql
CREATE TABLE video_streams (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    stream_index INTEGER NOT NULL,
    stream_type TEXT NOT NULL, -- 'video'|'audio'|'subtitle'|'data'
    codec_name TEXT,
    codec_long_name TEXT,
    profile TEXT,
    level TEXT,
    width INTEGER,
    height INTEGER,
    bitrate INTEGER,
    framerate REAL,
    channels INTEGER,
    channel_layout TEXT,
    sample_rate INTEGER,
    language TEXT,
    title TEXT,
    default_track BOOLEAN,
    forced_track BOOLEAN,
    hearing_impaired BOOLEAN,
    pix_fmt TEXT,
    color_space TEXT,
    color_primaries TEXT,
    color_transfer TEXT,
    hdr_type TEXT,
    duration_seconds REAL,
    tags TEXT, -- JSON
    created_at TEXT NOT NULL
);
CREATE INDEX idx_video_streams_version ON video_streams(version_id);
CREATE INDEX idx_video_streams_type ON video_streams(stream_type);
```

**Enhanced subtitle_version_matches**:
```sql
ALTER TABLE subtitle_version_matches ADD COLUMN match_type TEXT; -- 'external_filename'|'internal_stream'|'content_hash'|'llm'
ALTER TABLE subtitle_version_matches ADD COLUMN external_file_path TEXT;
ALTER TABLE subtitle_version_matches ADD COLUMN internal_stream_index INTEGER;
ALTER TABLE subtitle_version_matches ADD COLUMN language_confirmed TEXT;
ALTER TABLE subtitle_version_matches ADD COLUMN content_hash TEXT;
```

---

### Stage 7: Validation Rules (Enforced at Write Time)

```go
func ValidateMovie(m *Movie) error {
    if m.CanonicalTitle == "" || len(m.CanonicalTitle) < 2 {
        return errors.New("canonical_title required")
    }
    if m.Year < 1888 || m.Year > time.Now().Year()+2 {
        return errors.New("year out of range")
    }
    if m.TMDBID <= 0 {
        return errors.New("tmdb_id required")
    }
    if m.IMDBID == "" || !strings.HasPrefix(m.IMDBID, "tt") || len(m.IMDBID) < 7 {
        return errors.New("imdb_id required (ttXXXXXXX)")
    }
    if m.Plot == "" || len(m.Plot) < 50 {
        return errors.New("plot required (>50 chars)")
    }
    if m.Language == "" || len(m.Language) != 2 {
        return errors.New("language required (ISO 639-1)")
    }
    if m.Actors == "" || len(m.Actors) < 5 {
        return errors.New("actors required")
    }
    if m.ScoreIMDB < 0 || m.ScoreIMDB > 10 {
        return errors.New("score_imdb out of range")
    }
    if m.ScoreRottenTomatoes < 0 || m.ScoreRottenTomatoes > 100 {
        return errors.New("score_rotten_tomatoes out of range")
    }
    if m.PosterPath == "" || !strings.Contains(m.PosterPath, "image.tmdb.org/t/p/original") {
        return errors.New("poster_path must be TMDB original URL")
    }
    if m.LocalPosterPath == "" {
        return errors.New("local_poster_path required")
    }
    // ... more validations
    return nil
}

func ValidateVersion(v *VersionRow) error {
    if v.QualityLabel == "" || v.QualityLabel == "Unknown" {
        return errors.New("quality_label required and not Unknown")
    }
    if v.QualityScore <= 0 {
        return errors.New("quality_score must be > 0")
    }
    if v.VideoCodec == "" {
        return errors.New("video_codec required")
    }
    if v.AudioTracks == "" || !json.Valid([]byte(v.AudioTracks)) {
        return errors.New("audio_tracks required (valid JSON)")
    }
    if v.CoverPath == "" {
        return errors.New("cover_path required")
    }
    if v.AnalyzedAt == "" {
        return errors.New("analyzed_at required")
    }
    return nil
}
```

**Write Policy**: If validation fails → retry with next enrichment provider → if all fail → log error → mark status="failed" → DO NOT write incomplete data

---

### Stage 8: Configuration (Required API Keys)

**User must provide** (add to `llm.yaml` and `config.yaml`):

| Service | Key Name | Where to Get | Free Tier |
|---------|----------|--------------|-----------|
| TMDB | `api_read_access_token` | themoviedb.org/settings/api | ✅ Unlimited |
| OMDB | `api_key` | omdbapi.com/apikey.aspx | 1000/day free |
| Fanart.tv | `api_key` | fanart.tv/get-an-api-key | ✅ Personal free |
| OpenAI | `api_key` | platform.openai.com/api-keys | Pay-as-you-go |
| Anthropic | `api_key` | console.anthropic.com/settings/keys | Pay-as-you-go |
| Google Gemini | `api_key` | makersuite.google.com/app/apikey | ✅ Generous free |
| Bing Search | `api_key` | Azure Cognitive Services | 1000/mo free |
| Google Custom Search | `api_key` + `cx` | developers.google.com/custom-search | 100/day free |

**Config files to update**:
- `config.yaml.example` — add OMDB, Fanart.tv, Bing, Google Search configs
- `llm.yaml.example` — add all LLM provider configs with quality scores
- `config.yaml` — user fills in real keys (git-ignored)

---

## Implementation Order

### Week 1: Foundation
1. **Filename Parser** (`internal/parser/filename_parser.go`) — 200+ test cases
2. **Video Analyzer** (`internal/analyzer/video_analyzer.go`) — ffprobe wrapper
3. **Quality Calculator** — algorithm implementation
4. **Unit tests** for all three

### Week 2: Metadata Enrichment Core
5. **TMDB Provider** — search, details, credits, images, alternative titles, watch providers
6. **OMDB Provider** — search by IMDB ID/title+year
7. **Fanart.tv Provider** — artwork (logos, clearart, discart)
8. **Enricher Chain** — sequential with validation
9. **Integration tests** with real API calls

### Week 3: Assets & Covers
10. **Cover Downloader** — multi-source (TMDB → Fanart → Web Search) with validation
11. **Thumbnail Generator** — multiple sizes from original
12. **Asset Manager** — naming, dedup, git tracking

### Week 4: Subtitle & Stream Analysis
13. **Subtitle Analyzer** — external + internal, language detection, OCR
14. **Video Streams Table** — schema migration + storage
15. **Subtitle Matching** — many-to-many with confidence

### Week 5: LLM & Web Search
16. **LLM Disambiguation** — provider chain with real keys
17. **Web Search Fallback** — Bing → Google → DuckDuckGo for covers
18. **Prompt Engineering** — disambiguation + subtitle analysis prompts

### Week 6: Database & Integration
19. **Schema Migration** — ALTER TABLE + new tables + indexes
20. **Validation Layer** — enforce at write time
21. **Full Pipeline Integration** — scanner.go rewrite
22. **End-to-end tests** — fresh scan, rescan, enable/disable

### Week 7: Operations & Documentation
23. **Automated Test Suite** — `test_phase1.sh` rewrite with validation
24. **Monitoring** — enrichment success rates, API quota, cover downloads
25. **Documentation** — API integration guide, schema migration guide, ops runbook
26. **Full Re-scan** — run on both endpoints, verify 100% completeness

---

## Testing Strategy

### Unit Tests (go test)
- Filename parser: 200+ cases
- Quality calculator: 50+ known files
- Video analyzer: mock ffprobe JSON
- TMDB/OMDB/Fanart: mock HTTP responses
- Validation rules: pass/fail cases

### Integration Tests
- Real API calls (rate-limited)
- Full file → parse → analyze → enrich → store
- Cover download validation
- Subtitle matching accuracy

### Automated Test Suite (`test_phase1.sh`)
```bash
# 1. Fresh DB scan from zero
# 2. Verify ALL movies have complete metadata (validation rules)
# 3. Verify ALL versions have quality_label != Unknown, quality_score > 0
# 4. Verify ALL covers exist at original resolution (dimensions check)
# 5. Verify subtitle_version_matches > 0 for movies with subtitles
# 6. Rescan — no duplicates, updated_at changes
# 7. Enable/disable endpoint — filtered results
# 8. API server — all endpoints return complete data
# 9. Cover resize — all sizes work
# 10. Search — returns enriched results
```

### Success Criteria (ALL must pass)
- [ ] 0 movies with `tmdb_id = 0`
- [ ] 0 movies with empty `plot` / `language` / `actors`
- [ ] 0 movies with `score_imdb = 0.0`
- [ ] 0 versions with `quality_label = "Unknown"`
- [ ] 0 versions with `quality_score <= 0`
- [ ] 0 versions missing `video_codec` / `audio_tracks` JSON
- [ ] 0 movies missing `cover_path` (file exists)
- [ ] 0 movies with cover dimensions < 1500px width
- [ ] `subtitle_version_matches` count > 0 for subtitled movies
- [ ] All API endpoints return complete data
- [ ] Full scan completes in < 2 hours for both endpoints

---

## Documentation Deliverables

1. **API Integration Guide** (`docs/api-integration.md`) — all providers, endpoints, rate limits, error handling
2. **Schema Migration Guide** (`docs/schema-migration.md`) — ALTER TABLEs, new tables, rollback
3. **Operations Runbook** (`docs/operations.md`) — scan commands, monitoring, troubleshooting
4. **Configuration Reference** (`docs/configuration.md`) — all config options, required API keys
5. **Architecture Overview** (`docs/architecture.md`) — pipeline diagram, data flow
6. **Testing Guide** (`docs/testing.md`) — unit, integration, automated suite

---

## Risks & Mitigations

| Risk | Likelihood | Impact | Mitigation |
|------|------------|--------|------------|
| TMDB rate limits | High | Medium | Token bucket (4/sec), cache results, retry with backoff |
| OMDB/Fanart.tv missing keys | Medium | Medium | Graceful degradation, log warnings, continue with TMDB only |
| LLM API costs | Low | Low | Only on ambiguous (<10%), use cheap models (GPT-4o-mini, Haiku) |
| Web search quota exceeded | Low | Low | Multiple providers, cache results, only for missing covers |
| SMB timeout on large files | Medium | Medium | ffprobe with `-read_intervals`, timeout config, skip problematic |
| Cyrillic filename encoding | Low | High | Go handles UTF-8 natively, test explicitly |
| Schema migration on large DB | Low | High | Test on copy first, transactional, backup before |

---

## Approval

**Human Partner Approval**: ✅ "Full Rewrite (Recommended)"

**Builder Check**: This design is ready for implementation planning. The next step is invoking `superpowers:writing-plans` to create the detailed task breakdown.

---

## Next Steps

1. Invoke `superpowers:writing-plans` to create `01_TASKS.yaml` for orchestration
2. Begin Week 1 implementation: Filename Parser + Video Analyzer + Quality Calculator
3. Create test fixtures for all components
4. Set up CI for automated testing