# Comprehensive Fix Plan: Full Movie Metadata Enrichment

## Current State Analysis (from DB inspection)

### Critical Failures
1. **Filename parsing produces garbage** - "The Gate 1080p BluRay x264 [YTS AG]" instead of "The Gate" + 1987
2. **No TMDB enrichment happening** - All `tmdb_id=0`, `imdb_id=""`, `plot=""`, `language=""`, `actors=""`, scores=0.0
3. **No LLM calls** - API keys are placeholders, sequential config works but no valid keys
4. **No covers downloaded** - almost no cover assets existed for the version rows
5. **Quality = "Unknown" / "1080p" only** - No bitrate, codec, HDR, audio channel analysis
6. **No video metadata extraction** - No ffprobe analysis of streams
7. **No audio/subtitle stream analysis** - Internal tracks not read
8. **subtitle_version_matches = 0** - Bug in match recording

---

## Phase 1: Filename Parsing Overhaul

### 1.1 Advanced Filename Parser
- Use regex patterns for common release naming conventions
- Extract: title, year, quality, source, codec, audio, group, edition
- Handle Cyrillic titles, multi-part movies, TV series
- Return structured `ParsedFilename` with confidence score

### 1.2 Release Group Database
- Maintain list of known release groups (YTS, GalaxyRG, EVO, etc.)
- Map group → quality expectations

---

## Phase 2: Video File Deep Analysis (ffprobe)

### 2.1 Stream Extraction
For each video file, run ffprobe to extract:
- **Video stream**: codec, profile, level, resolution, bitrate, frame rate, HDR (HDR10, Dolby Vision), color space, chroma subsampling
- **Audio streams**: all tracks - codec, channels, sample rate, bitrate, language, title, default/forced flags
- **Subtitle streams**: all tracks - codec, language, title, default/forced, hearing impaired flags
- **Chapters**: if present
- **Format**: container, duration, overall bitrate, size

### 2.2 Quality Determination Algorithm
```
Quality Score = 
  Resolution (4K=100, 1080p=80, 720p=60, SD=40)
+ Codec efficiency (AV1=20, HEVC=15, VP9=10, AVC=5)
+ HDR bonus (Dolby Vision=15, HDR10=10, HLG=5)
+ Audio quality (TrueHD/Atmos=15, DTS-HD=12, DTS=8, AC3=5, AAC=3)
+ Source quality (BluRay/Remux=20, WEB-DL=15, WEBRip=10, HDTV=5, DVD=2)
= Total (max ~170)
```

### 2.3 Quality Labels
- "4K Remux HDR" / "4K BluRay" / "1080p Remux" / "1080p BluRay" / "1080p WEB-DL" / "1080p WEBRip" / "720p" / "SD"

---

## Phase 3: Multi-Source Metadata Enrichment Pipeline

### 3.1 Enrichment Chain (with fallbacks)
```
1. TMDB (primary) - search by clean title + year
   → Get: tmdb_id, imdb_id, canonical_title, year, plot, language, genres, 
        poster_path (original), backdrop_path, vote_average, vote_count,
        cast, crew, runtime, certification, keywords, videos, images,
        alternative_titles, translations, release_dates, watch/providers
   → If multiple results: disambiguate using folder name, file metadata, year

2. OMDB (fallback) - search by title + year + imdb_id if known
   → Get: additional plot, ratings (IMDb, Rotten Tomatoes, Metacritic),
        awards, box office, DVD release, production, website

3. TVDB (for TV content) - if detected as series
   → Get: series metadata, episode data, season posters

4. TMDb Alternative Titles - for fuzzy matching
   → Search by original title, translations

5. LLM Disambiguation (only when confidence < 0.85)
   → Send: parsed filename, folder structure, video metadata, TMDB candidates
   → Get: confirmed match with reasoning
```

### 3.2 Data Completeness Requirements
**Every movie MUST have:**
- `canonical_title` (clean, official title)
- `year` (release year)
- `tmdb_id` (non-zero)
- `imdb_id` (non-empty)
- `plot` (non-empty, >50 chars)
- `language` (ISO 639-1)
- `actors` (comma-separated, top 5+)
- `score_imdb` (0.0-10.0)
- `score_rotten_tomatoes` (0-100)
- `score_metacritic` (0-100)
- `genres` (array)
- `runtime` (minutes)
- `certification` (MPAA/BBFC)
- `poster_path` (TMDB original size URL)
- `backdrop_path` (TMDB original size URL)
- `keywords` (array)
- `cast` (JSON array with character names)
- `crew` (JSON array with departments)
- `release_dates` (per country with certification)
- `watch_providers` (streaming availability)

---

## Phase 4: Cover/Artwork Acquisition (Ultra High Res)

### 4.1 Source Priority (all at ORIGINAL resolution)
1. **TMDB** - `original` size poster/backdrop (typically 2000x3000+)
2. **Fanart.tv** - high-res artwork (requires API key, free tier)
3. **The Movie Database (TMDb) Images API** - all available sizes
4. **OMDB** - poster URL (often lower quality, fallback)
5. **Bing Image Search / Google Custom Search** - for missing covers
6. **Wikipedia / Wikimedia Commons** - public domain / CC licensed
7. **Local generation** - extract frame from video at key moment

### 4.2 Cover Requirements
- **Minimum**: 1500x2250 (poster) / 3840x2160 (backdrop)
- **Preferred**: 2000x3000+ / 4K+
- **Format**: JPEG 95% quality, also save WebP
- **Naming**: `cover_{movie_id}.jpg`, `backdrop_{movie_id}.jpg`
- **Validation**: Verify download, check dimensions, hash for dedup

### 4.3 Additional Art Assets
- `logo_{movie_id}.png` (transparent logo from Fanart.tv)
- `clearart_{movie_id}.png` (character art)
- `discart_{movie_id}.png` (disc art)
- `thumb_{movie_id}_{size}.jpg` (multiple sizes: 180p, 360p, 720p, 1080p)

---

## Phase 5: Subtitle & Audio Analysis

### 5.1 External Subtitle Files
- Parse: SRT, ASS/SSA, SUB, VTT, IDX/SUB, PGS/SUP
- Extract: language (from filename or content), format, encoding
- Analyze content: dialogue count, timing quality, completeness
- OCR for image-based (PGS/SUP) using Tesseract

### 5.2 Internal Subtitle Streams (from ffprobe)
- Extract all subtitle tracks with metadata
- Language detection from track metadata + content sampling
- Format identification (SRT, ASS, PGS, VOBSub, etc.)

### 5.3 Audio Track Analysis
- All audio tracks: codec, channels, layout, language, title
- Identify: primary audio, commentary, audio description, alternate languages
- Quality flags: lossless, Atmos, DTS:X, TrueHD, DTS-HD MA

### 5.4 Subtitle-to-Version Matching
- External subtitles → match by filename (base name + language)
- Internal subtitles → match by stream index + language
- Many-to-many: one subtitle file can match multiple versions (same movie, different encodes)
- Confidence scoring: filename match (0.9), language match (0.7), content hash (1.0)

---

## Phase 6: LLM Integration (Real API Keys Needed)

### 6.1 Required API Keys (User must provide)
| Provider | Purpose | Cost |
|----------|---------|------|
| OpenAI (GPT-4o-mini) | Primary disambiguation | ~$0.15/1M tokens |
| Anthropic (Claude 3.5 Haiku) | Fallback disambiguation | ~$0.25/1M tokens |
| Google (Gemini 1.5 Flash) | Additional fallback | Free tier generous |
| **Local Ollama** | Zero-cost fallback | Free (local) |

### 6.2 LLM Prompts
**Disambiguation Prompt:**
```
Given:
- Parsed filename: {parsed}
- Folder path: {folder}
- Video metadata: {ffprobe_summary}
- TMDB candidates: [{id, title, year, overview, poster}]

Return JSON: {tmdb_id, confidence, reasoning, alternative_titles_checked}
```

**Subtitle Analysis Prompt:**
```
Analyze subtitle content for language verification and quality:
- First 50 lines: {sample}
- Format: {format}
- Detected language: {lang}

Return: {confirmed_language, quality_score, issues_found}
```

---

## Phase 7: Public Web Search for Missing Covers

### 7.1 Search Strategy
When TMDB/Fanart.tv have no poster:
1. Query: `"{canonical_title} {year} movie poster high resolution"`
2. Filter: image size > 1500px width, aspect ratio ~0.67 (poster)
3. Sources: Bing Images, Google Custom Search, DuckDuckGo
4. Validate: download, check dimensions, perceptual hash vs existing
4. Attribution: log source URL for compliance

### 7.2 APIs to Register
- **Bing Image Search API** (Azure) - 1000 free/month
- **Google Custom Search API** - 100 free/day
- **DuckDuckGo Instant Answer** - free, no key

---

## Phase 8: Database Schema Enhancements

### 8.1 New Columns (movies table)
```sql
ALTER TABLE movies ADD COLUMN imdb_rating REAL;
ALTER TABLE movies ADD COLUMN rotten_tomatoes_rating INTEGER;
ALTER TABLE movies ADD COLUMN metacritic_rating INTEGER;
ALTER TABLE movies ADD COLUMN genres TEXT;           -- JSON array
ALTER TABLE movies ADD COLUMN keywords TEXT;         -- JSON array
ALTER TABLE movies ADD COLUMN cast TEXT;             -- JSON array
ALTER TABLE movies ADD COLUMN crew TEXT;             -- JSON array
ALTER TABLE movies ADD COLUMN runtime INTEGER;
ALTER TABLE movies ADD COLUMN certification TEXT;
ALTER TABLE movies ADD COLUMN release_dates TEXT;    -- JSON
ALTER TABLE movies ADD COLUMN watch_providers TEXT;  -- JSON
ALTER TABLE movies ADD COLUMN backdrop_path TEXT;
ALTER TABLE movies ADD COLUMN logo_path TEXT;
ALTER TABLE movies ADD COLUMN clearart_path TEXT;
ALTER TABLE movies ADD COLUMN discart_path TEXT;
ALTER TABLE movies ADD COLUMN last_enriched_at TEXT;
ALTER TABLE movies ADD COLUMN enrichment_status TEXT; -- 'complete'|'partial'|'failed'
ALTER TABLE movies ADD COLUMN enrichment_version INTEGER DEFAULT 1;
```

### 8.2 New Columns (movie_versions table)
```sql
ALTER TABLE movie_versions ADD COLUMN video_codec TEXT;
ALTER TABLE movie_versions ADD COLUMN video_profile TEXT;
ALTER TABLE movie_versions ADD COLUMN video_bitrate INTEGER;
ALTER TABLE movie_versions ADD COLUMN video_framerate REAL;
ALTER TABLE movie_versions ADD COLUMN video_resolution TEXT;
ALTER TABLE movie_versions ADD COLUMN video_hdr TEXT;           -- 'HDR10'|'Dolby Vision'|'HLG'|''
ALTER TABLE movie_versions ADD COLUMN video_colorspace TEXT;
ALTER TABLE movie_versions ADD COLUMN video_chroma TEXT;
ALTER TABLE movie_versions ADD COLUMN audio_tracks TEXT;        -- JSON array
ALTER TABLE movie_versions ADD COLUMN subtitle_tracks TEXT;     -- JSON array
ALTER TABLE movie_versions ADD COLUMN chapters TEXT;            -- JSON
ALTER TABLE movie_versions ADD COLUMN container_format TEXT;
ALTER TABLE movie_versions ADD COLUMN overall_bitrate INTEGER;
ALTER TABLE movie_versions ADD COLUMN duration_seconds REAL;
ALTER TABLE movie_versions ADD COLUMN quality_label TEXT;       -- computed label
ALTER TABLE movie_versions ADD COLUMN quality_score INTEGER;    -- 0-200
ALTER TABLE movie_versions ADD COLUMN analysis_version INTEGER DEFAULT 1;
ALTER TABLE movie_versions ADD COLUMN analyzed_at TEXT;
```

### 8.3 New Table: video_analysis
```sql
CREATE TABLE video_analysis (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL REFERENCES movie_versions(id),
    stream_index INTEGER NOT NULL,
    stream_type TEXT NOT NULL,  -- 'video'|'audio'|'subtitle'|'data'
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
    codec_tag TEXT,
    pix_fmt TEXT,
    color_space TEXT,
    color_primaries TEXT,
    color_transfer TEXT,
    hdr_type TEXT,
    duration_seconds REAL,
    tags TEXT,  -- JSON
    created_at TEXT NOT NULL
);
CREATE INDEX idx_video_analysis_version ON video_analysis(version_id);
```

### 8.4 Enhanced subtitle_version_matches
```sql
ALTER TABLE subtitle_version_matches ADD COLUMN match_type TEXT;  -- 'external_filename'|'internal_stream'|'content_hash'|'llm'
ALTER TABLE subtitle_version_matches ADD COLUMN external_file_path TEXT;
ALTER TABLE subtitle_version_matches ADD COLUMN internal_stream_index INTEGER;
ALTER TABLE subtitle_version_matches ADD COLUMN language_confirmed TEXT;
ALTER TABLE subtitle_version_matches ADD COLUMN content_hash TEXT;
```

---

## Phase 9: Testing & Validation

### 9.1 Unit Tests
- Filename parser: 100+ test cases covering all naming conventions
- Quality calculator: known files with expected scores
- TMDB matcher: disambiguation test cases
- Cover downloader: dimension validation, hash dedup

### 9.2 Integration Tests
- Full pipeline: file → parse → analyze → enrich → store
- Retry logic: network failures, rate limits
- LLM fallback: simulate provider failures

### 9.3 Validation Rules (enforced at write time)
```
MOVIE VALIDATION:
- canonical_title NOT NULL AND LENGTH > 2
- year BETWEEN 1888 AND (current_year + 2)
- tmdb_id > 0
- imdb_id LIKE 'tt%' AND LENGTH >= 7
- plot NOT NULL AND LENGTH > 50
- language IN (ISO 639-1 codes)
- actors NOT NULL AND LENGTH > 5
- score_imdb BETWEEN 0 AND 10
- score_rotten_tomatoes BETWEEN 0 AND 100
- poster_path NOT NULL AND STARTS WITH 'https://image.tmdb.org/t/p/original'
- cover_path NOT NULL AND FILE EXISTS

VERSION VALIDATION:
- quality_label NOT IN ('', 'Unknown')
- quality_score > 0
- video_codec NOT NULL
- audio_tracks NOT NULL AND JSON_VALID
- cover_path NOT NULL AND FILE EXISTS
- analyzed_at NOT NULL
```

---

## Phase 10: Automation & Operations

### 10.1 Rescan with Enrichment
- Full re-analysis of existing DB entries
- Incremental: only re-analyze versions where `analysis_version < current`
- Parallel workers with rate limiting

### 10.2 Monitoring
- Enrichment success rate per source
- API quota usage
- Cover download success/failure
- LLM call volume and cost

### 10.3 Documentation
- API integration guide
- Schema migration guide
- Operations runbook
- Troubleshooting guide

---

## Required User Actions (API Keys)

| Service | Key Needed | Where to Get | Cost |
|---------|------------|--------------|------|
| TMDB | ✅ Already have | themoviedb.org/settings/api | Free |
| OMDB | ❌ Need key | omdbapi.com/apikey.aspx | Free (1000/day) or $1/mo |
| Fanart.tv | ❌ Need key | fanart.tv/get-an-api-key | Free (personal) |
| OpenAI | ❌ Need key | platform.openai.com/api-keys | Pay-as-you-go |
| Anthropic | ❌ Need key | console.anthropic.com/settings/keys | Pay-as-you-go |
| Google Gemini | ❌ Need key | makersuite.google.com/app/apikey | Free tier |
| Bing Search | ❌ Need key | Azure Cognitive Services | 1000 free/mo |

---

## Implementation Priority Order

1. **Week 1**: Filename parser + ffprobe analyzer + quality calculator
2. **Week 2**: TMDB/OMDB enrichment pipeline with validation
3. **Week 3**: Cover downloader (multi-source) + asset management
4. **Week 4**: Subtitle/audio analysis + video_analysis table
5. **Week 5**: LLM integration + disambiguation
6. **Week 6**: Web search fallback + full re-scan + tests
7. **Week 7**: Documentation + monitoring + production hardening