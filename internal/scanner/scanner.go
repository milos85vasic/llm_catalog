package scanner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hirochachacha/go-smb2"
	"llm-catalog/internal/smb"

	"llm-catalog/internal/analyzer"
	"llm-catalog/internal/assets"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/metadata"
	"llm-catalog/internal/parser"
)

// Scanner walks endpoints recursively, detects movies, and populates the DB.
type Scanner struct {
	cfg      *config.Config
	database *sql.DB
	llm      *llm.Client
	smb      *smb.Client
	meta     *metadata.Enricher
	ast      *assets.Manager

	// llmMu guards sequential LLM execution.
	llmMu sync.Mutex

	// dbMu guards all database write operations (SQLite single-writer).
	dbMu sync.Mutex

	// filesProcessed counts files catalogued this run (for progress logging).
	filesProcessed int
	// filesMu guards filesProcessed.
	filesMu sync.Mutex
}

// New creates a Scanner wired with all subsystem clients.
func New(cfg *config.Config, database *sql.DB, llmClient *llm.Client, enricher *metadata.Enricher, assetMgr *assets.Manager) *Scanner {
	return &Scanner{
		cfg:      cfg,
		database: database,
		llm:      llmClient,
		meta:     enricher,
		ast:      assetMgr,
	}
}

// SetSMBClient attaches an SMB session for directory listing and file access.
func (s *Scanner) SetSMBClient(client *smb.Client) {
	s.smb = client
}

// Scan walks all configured endpoints, parallelized by root division.
func (s *Scanner) Scan(rescanOnly bool) error {
	slog.Info("starting scan", "rescan_only", rescanOnly, "endpoints", len(s.cfg.Endpoints))

	if len(s.cfg.Endpoints) == 0 {
		slog.Warn("no endpoints configured")
		return nil
	}

	if err := s.ast.EnsureDirs(); err != nil {
		return fmt.Errorf("ensure asset dirs: %w", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, len(s.cfg.Endpoints))

	for _, ep := range s.cfg.Endpoints {
		wg.Add(1)
		go func(endpoint config.Endpoint) {
			defer wg.Done()
			if !endpoint.Enabled {
				slog.Warn("endpoint disabled, skipping", "id", endpoint.ID, "root", endpoint.Root)
				return
			}
			if err := s.scanEndpoint(context.Background(), endpoint, rescanOnly); err != nil {
				errCh <- fmt.Errorf("endpoint %s: %w", endpoint.ID, err)
			}
		}(ep)
	}

	wg.Wait()
	close(errCh)

	var firstErr error
	for err := range errCh {
		if firstErr == nil {
			firstErr = err
		}
		slog.Error("scan error", "error", err)
	}

	slog.Info("scan complete")
	return firstErr
}

func (s *Scanner) scanEndpoint(ctx context.Context, ep config.Endpoint, rescanOnly bool) error {
	slog.Info("scanning endpoint", "id", ep.ID, "root", ep.Root)

	if !strings.HasPrefix(ep.Root, "smb://") {
		return fmt.Errorf("unsupported endpoint type %q: only smb:// roots supported in Phase 1", ep.Type)
	}

	var host string
	var port int
	var shareName string
	var rootDir string
	var err error
	host, port, shareName, rootDir, err = smb.ParseShareURL(ep.Root)

	// Dial SMB using per-endpoint credentials with retry
	scfg := smb.Config{
		Username:    ep.Username,
		Password:    ep.Password,
		Domain:      ep.Domain,
		Workstation: ep.Workgroup,
		Port:        port,
		Timeout:     time.Duration(ep.TimeoutSeconds) * time.Second,
	}
	if scfg.Timeout == 0 {
		scfg.Timeout = 30 * time.Second
	}

	var client *smb.Client
	var dialErr error
	retryCount := ep.RetryCount
	if retryCount <= 0 {
		retryCount = 3
	}
	retryDelay := time.Duration(ep.RetryDelaySeconds) * time.Second
	if retryDelay == 0 {
		retryDelay = 5 * time.Second
	}
	for attempt := 1; attempt <= retryCount; attempt++ {
		client, dialErr = smb.Dial(host, scfg)
		if dialErr == nil {
			break
		}
		if attempt < retryCount {
			slog.Warn("SMB dial attempt failed, retrying", "endpoint", ep.ID, "attempt", attempt, "max", retryCount, "error", dialErr)
			time.Sleep(retryDelay)
		}
	}
	if dialErr != nil {
		return fmt.Errorf("smb dial after %d attempts: %w", retryCount, dialErr)
	}
	defer client.Close()

	var share *smb2.Share
	var mountErr error
	for attempt := 1; attempt <= retryCount; attempt++ {
		share, mountErr = client.Mount(shareName)
		if mountErr == nil {
			break
		}
		if attempt < retryCount {
			slog.Warn("SMB mount attempt failed, retrying", "endpoint", ep.ID, "share", shareName, "attempt", attempt, "max", retryCount, "error", mountErr)
			time.Sleep(retryDelay)
		}
	}
	if mountErr != nil {
		return fmt.Errorf("mount share %q after %d attempts: %w", shareName, retryCount, mountErr)
	}
	depth := s.cfg.Scanner.RootDivisionDepth
	if depth <= 0 {
		depth = 1
	}

	startPath := rootDir
	if startPath == "" {
		startPath = "."
	}

	divDirs, err := collectDivisionDirs(share, startPath, depth)
	if err != nil {
		return fmt.Errorf("collect division dirs: %w", err)
	}

	if len(divDirs) <= 1 {
		return s.walkDirectory(ctx, ep, share, startPath, rescanOnly)
	}

	// Process each division directory in its own goroutine, limited by worker count
	var divWg sync.WaitGroup
	divErrCh := make(chan error, len(divDirs))

	workerCount := s.cfg.Scanner.WorkerCount
	if workerCount <= 0 {
		workerCount = 4
	}
	sem := make(chan struct{}, workerCount)

	for _, divDir := range divDirs {
		sem <- struct{}{} // acquire slot
		divWg.Add(1)
		go func(dir string) {
			defer divWg.Done()
			defer func() { <-sem }() // release slot
			if err := s.walkDirectory(ctx, ep, share, dir, rescanOnly); err != nil {
				divErrCh <- fmt.Errorf("division dir %q: %w", dir, err)
			}
		}(divDir)
	}

	divWg.Wait()
	close(divErrCh)

	var firstErr error
	for err := range divErrCh {
		if firstErr == nil {
			firstErr = err
		}
		slog.Error("division scan error", "error", err)
	}

	return firstErr
}

// collectDivisionDirs returns subdirectories at the given depth for root division.
func collectDivisionDirs(share *smb2.Share, startPath string, depth int) ([]string, error) {

	if depth <= 1 {
		return []string{startPath}, nil
	}

	entries, err := smb.ListDir(share, startPath)
	if err != nil {
		return nil, err
	}

	var dirs []string
	for _, e := range entries {
		if e.IsDir {
			subPath := filepath.Join(startPath, e.Name)
			subDirs, err := collectDivisionDirs(share, subPath, depth-1)
			if err != nil {
				slog.Warn("failed to collect sub-division dirs", "path", subPath, "error", err)
				continue
			}
			dirs = append(dirs, subDirs...)
		}
	}

	if len(dirs) == 0 {
		return []string{startPath}, nil
	}
	return dirs, nil
}

func (s *Scanner) walkDirectory(ctx context.Context, ep config.Endpoint, share *smb2.Share, dirPath string, rescanOnly bool) error {

	entries, err := smb.ListDir(share, dirPath)
	if err != nil {
		slog.Warn("failed to list directory", "path", dirPath, "error", err)
		return nil // skip unreadable dirs, continue
	}
	slog.Info("walkDirectory entries", "path", dirPath, "count", len(entries))

	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		fullPath := filepath.Join(dirPath, entry.Name)

		if entry.IsDir {
			if err := s.walkDirectory(ctx, ep, share, fullPath, rescanOnly); err != nil {
				return err
			}
			continue
		}

		if !isVideoFile(entry.Name, s.cfg.Scanner.VideoExtensions) {
			continue
		}

		s.filesMu.Lock()
		s.filesProcessed++
		count := s.filesProcessed
		s.filesMu.Unlock()
		if count%10 == 0 {
			slog.Info("scan progress", "files_processed", count, "path", fullPath)
		}

		if err := s.processVideoFile(ctx, ep, share, fullPath, entry.Size, entry.ModTime, rescanOnly); err != nil {
			slog.Warn("failed to process video file", "path", fullPath, "error", err)
		}
	}

	return nil
}

func (s *Scanner) processVideoFile(ctx context.Context, ep config.Endpoint, share *smb2.Share, filePath string, fileSize int64, modTime time.Time, rescanOnly bool) error {
	slog.Debug("processing video file", "path", filePath)

	// Compute fingerprint: path + size + mtime [+ hash unless fast_scan]
	var fingerprint string
	var err error
	if s.cfg.Scanner.FastScan {
		// Fast mode: skip content hash, use path + size + mtime only
		data := fmt.Sprintf("%s|%d|%d", filePath, fileSize, modTime.Unix())
		sum := sha256.Sum256([]byte(data))
		fingerprint = hex.EncodeToString(sum[:])
	} else {
		fingerprint, err = s.computeFingerprint(share, filePath, fileSize, modTime)
		if err != nil {
			return fmt.Errorf("compute fingerprint: %w", err)
		}
	}

	// Change detection: skip if fingerprint unchanged (unless full rescan)
	if rescanOnly {
		stored, err := db.GetScanState(s.database, filePath)
		if err != nil {
			slog.Warn("scan state lookup failed", "path", filePath, "error", err)
		}
		if stored == fingerprint {
			// Check if processing is complete — if not, re-process even if fingerprint unchanged
			processingStatus, err := db.GetProcessingStatus(s.database, filePath)
			if err == nil && processingStatus == "complete" {
				slog.Debug("file unchanged and processing complete, skipping", "path", filePath)
				return nil
			}
			slog.Debug("file unchanged but processing incomplete, re-processing", "path", filePath, "status", processingStatus)
		}
	}

	// Dedupe: skip if this fingerprint already exists for another version AND processing is complete
	count, err := db.CountByFingerprint(s.database, fingerprint)
	if err != nil {
		return fmt.Errorf("count fingerprint: %w", err)
	}
	if count > 0 {
		processingStatus, err := db.GetProcessingStatusByFingerprint(s.database, fingerprint)
		if err == nil && processingStatus == "complete" {
			slog.Debug("fingerprint already catalogued with complete processing, skipping", "path", filePath)
			return nil
		}
		slog.Debug("fingerprint exists but processing incomplete, re-processing", "path", filePath, "status", processingStatus)
	}

	// Deterministic video analysis via ffprobe over the SMB handle. This yields
	// the stream/quality metadata stored on the version row and in video_streams,
	// and gives the LLM fallback real stream context.
	analysis, analysisErr := analyzer.AnalyzeVideo(ctx, share, filePath, fileSize)
	if analysisErr != nil {
		slog.Warn("video analysis failed", "path", filePath, "error", analysisErr)
	}

	// Deterministic detection: parse title from filename
	parsed := parser.ParseFilename(filepath.Base(filePath), filepath.Dir(filePath))
	title, year, confidence := parsed.Title, parsed.Year, parsed.Confidence

	threshold := s.cfg.Scanner.MetadataConfidenceThreshold
	if threshold <= 0 {
		threshold = 0.7
	}

	var movie *metadata.Movie
	usedLLM := false

	if confidence >= threshold {
		// Deterministic detection succeeded — enrich via TMDB/OMDB
		parsed := &parser.ParsedFilename{Title: title, Year: year, Confidence: confidence}
		movie, err = s.meta.Enrich(ctx, parsed, analysis)
		if err != nil {
			slog.Warn("metadata enrichment failed for deterministic title", "title", title, "error", err)
			movie = &metadata.Movie{CanonicalTitle: title, Year: year}
		}
	} else {
		// OpenCV deterministic cross-check for ambiguous content (bare .avi/.mkv)
		ocvTitle, ocvYear, ocvConf := opencvCrossCheck(filePath)
		if ocvConf >= threshold {
			title, year, confidence = ocvTitle, ocvYear, ocvConf
			slog.Debug("OpenCV cross-check identified movie", "path", filePath, "title", title, "year", year, "confidence", confidence)
			parsed := &parser.ParsedFilename{Title: title, Year: year, Confidence: confidence}
			movie, err = s.meta.Enrich(ctx, parsed, analysis)
			if err != nil {
				slog.Warn("metadata enrichment failed for OpenCV title", "title", title, "error", err)
				movie = &metadata.Movie{CanonicalTitle: title, Year: year}
			}
		} else {
			// Ambiguous — use LLM only (sequential, with fallback)
			s.llmMu.Lock()
			ident, identErr := s.llm.IdentifyMovie(fmt.Sprintf("Identify the movie from this filename: %s", filepath.Base(filePath)))
			s.llmMu.Unlock()
			if identErr != nil {
				slog.Warn("LLM identification failed", "path", filePath, "error", identErr)
				movie = &metadata.Movie{CanonicalTitle: title, Year: year}
			} else {
				usedLLM = true
				parsed := &parser.ParsedFilename{Title: ident.Title, Year: ident.Year, Confidence: confidence}
				movie, err = s.meta.Enrich(ctx, parsed, analysis)
				if err != nil {
					slog.Warn("metadata enrichment failed for LLM title", "title", ident.Title, "error", err)
					movie = &metadata.Movie{CanonicalTitle: ident.Title, Year: ident.Year}
				}
			}
		}
	}

	if movie == nil {
		movie = &metadata.Movie{CanonicalTitle: title, Year: year}
	}

	// Atomic transaction: upsert movie + insert version together
	s.dbMu.Lock()
	defer s.dbMu.Unlock()

	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	// Upsert canonical movie within transaction
	movieRow := db.MovieRow{
		CanonicalTitle:      movie.CanonicalTitle,
		Year:                movie.Year,
		TMDBID:              movie.TMDBID,
		IMDBID:              movie.IMDBID,
		Plot:                movie.Plot,
		Language:            movie.Language,
		Actors:              movie.Actors,
		ScoreIMDB:           movie.ScoreIMDB,
		ScoreRottenTomatoes: movie.ScoreRottenTomatoes,
	}
	movieID, err := db.UpsertMovieTx(tx, movieRow)
	if err != nil {
		return fmt.Errorf("upsert movie tx: %w", err)
	}

	// Generate assets (cover from poster, thumbnails, frames)
	coverPath := ""
	thumbLow := ""
	thumbHigh := ""
	var framePaths []string

	if movie.PosterPath != "" {
		posterURL := s.posterURL(movie.PosterPath, s.cfg.Assets.CoverSize)
		coverPath, err = s.ast.DownloadCover(int(movieID), posterURL)
		if err != nil {
			slog.Warn("cover download failed", "movie", movie.CanonicalTitle, "error", err)
		}
	}

	if coverPath != "" {
		thumbLow, thumbHigh, err = s.ast.GenerateThumbnails(int(movieID), coverPath)
		if err != nil {
			slog.Warn("thumbnail generation failed", "movie", movie.CanonicalTitle, "error", err)
		}
	}

	if s.cfg.Assets.GenerateVideoThumbnails {
		// ffmpeg reads the film through the loopback Range server, so frames are
		// extracted without downloading the file or buffering it in memory. This
		// is why no size guard is needed here any more.
		mediaURL, stopMedia, serveErr := analyzer.ServeMedia(share, filePath, fileSize)
		if serveErr != nil {
			slog.Warn("expose video for frame extraction failed", "path", filePath, "error", serveErr)
		} else {
			framePaths, err = s.ast.GenerateFrames(int(movieID), mediaURL)
			stopMedia()
			if err != nil {
				slog.Warn("frame generation failed", "path", filePath, "error", err)
			}
		}
	}

	// Track subtitles for this version
	subtitleLangs := ""
	subtitleExts := s.cfg.Scanner.SubtitleExtensions
	if len(subtitleExts) == 0 {
		subtitleExts = []string{".srt", ".sub", ".vtt", ".ass", ".ssa"}
	}
	dirPath := filepath.Dir(filePath)
	baseName := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	var subtitlePaths []string
	var pendingSubtitles []struct {
		path    string
		lang    string
		format  string
		content string
	}
	for _, ext := range subtitleExts {
		subPath := filepath.Join(dirPath, baseName+ext)
		exists, err := smb.FileExists(share, subPath)
		if err != nil {
			slog.Warn("subtitle existence check failed", "path", subPath, "error", err)
			continue
		}
		if exists {
			subtitlePaths = append(subtitlePaths, subPath)
			lang := guessLanguageFromExt(ext)
			if subtitleLangs != "" {
				subtitleLangs += ","
			}
			subtitleLangs += lang
			// Read subtitle text for storage
			subContent, err := smb.ReadFile(share, subPath)
			if err != nil {
				slog.Warn("subtitle read failed", "path", subPath, "error", err)
				continue
			}
			pendingSubtitles = append(pendingSubtitles, struct {
				path    string
				lang    string
				format  string
				content string
			}{
				path:    subPath,
				lang:    lang,
				format:  guessFormatFromExt(ext),
				content: string(subContent),
			})
		}
	}

	// Insert version row within same transaction (needs versionID before assets/subtitles).
	// Assets reference movie_versions(id), so they cannot be inserted before this.
	versionRow := db.VersionRow{
		MovieID:           movieID,
		EndpointID:        ep.ID,
		DirectoryPath:     dirPath,
		FilePath:          filePath,
		RemoteURL:         ep.Root + filePath,
		Quality:           detectQuality(filepath.Base(filePath)),
		SubtitleLanguages: subtitleLangs,
		CoverPath:         coverPath,
		ThumbnailLowPath:  thumbLow,
		ThumbnailHighPath: thumbHigh,
		FramePaths:        strings.Join(framePaths, ","),
		Fingerprint:       fingerprint,
		ProcessingStatus:  "complete",
	}

	// Merge deterministic ffprobe analysis into the version row.
	if analysis != nil {
		versionRow.QualityLabel = analysis.QualityLabel
		versionRow.QualityScore = analysis.QualityScore
		versionRow.ContainerFormat = analysis.ContainerFormat
		versionRow.OverallBitrate = analysis.OverallBitrate
		versionRow.DurationSeconds = analysis.DurationSeconds
		versionRow.VideoHDR = analysis.HDRType
		versionRow.AnalysisVersion = 1
		versionRow.AnalyzedAt = analysis.AnalyzedAt

		if analysis.VideoStream != nil {
			vs := analysis.VideoStream
			versionRow.VideoCodec = vs.CodecName
			versionRow.VideoProfile = vs.Profile
			versionRow.VideoBitrate = vs.Bitrate
			versionRow.VideoFramerate = vs.Framerate
			versionRow.VideoResolution = fmt.Sprintf("%dx%d", vs.Width, vs.Height)
			versionRow.VideoColorspace = vs.ColorSpace
			versionRow.VideoChroma = vs.PixFmt
		}

		if tracks := audioTracksJSON(analysis.AudioStreams); tracks != "" {
			versionRow.AudioTracks = tracks
		}
		if tracks := subtitleTracksJSON(analysis.SubtitleStreams); tracks != "" {
			versionRow.SubtitleTracks = tracks
		}
	}

	versionID, err := db.InsertVersionTx(tx, versionRow)
	if err != nil {
		return fmt.Errorf("insert version tx: %w", err)
	}

	// Persist every stream of this version for per-track querying.
	if analysis != nil {
		if err := insertStreamsTx(tx, versionID, analysis); err != nil {
			slog.Warn("video stream insert failed", "path", filePath, "error", err)
		}
	}

	// Record generated assets against the version they belong to.
	if err := insertAssetsTx(tx, versionID, coverPath, thumbLow, thumbHigh, framePaths); err != nil {
		slog.Warn("asset tracking failed", "path", filePath, "error", err)
	}

	// Insert subtitle rows linking to version and movie
	for _, sub := range pendingSubtitles {
		subID, err := db.InsertSubtitleTx(tx, versionID, movieID, sub.lang, sub.path, sub.format)
		if err != nil {
			slog.Warn("subtitle insert failed", "path", sub.path, "error", err)
			continue
		}
		// Record many-to-many match between this subtitle and this version
		if err := db.InsertSubtitleVersionMatchTx(tx, subID, versionID, 1.0, "filename_match"); err != nil {
			slog.Warn("subtitle version match insert failed", "path", sub.path, "error", err)
		}
	}

	// Record scan state
	if err := db.UpsertScanStateTx(tx, dirPath, filePath, fingerprint); err != nil {
		return fmt.Errorf("upsert scan state tx: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}

	// Write asset files to disk outside transaction (idempotent)
	if coverPath != "" {
		// cover already downloaded by DownloadCover above
	}

	_ = usedLLM // reserved for future telemetry

	slog.Info("catalogued movie", "title", movie.CanonicalTitle, "year", movie.Year, "path", filePath, "subtitles", subtitlePaths, "llmUsed", usedLLM)
	return nil
}

// guessLanguageFromExt guesses a subtitle language code from its file extension.
func guessLanguageFromExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".srt", ".sub", ".vtt", ".ass", ".ssa":
		// Cannot determine language from extension alone; default to unknown.
		return "und"
	default:
		return "und"
	}
}

// guessFormatFromExt guesses a subtitle format code from its file extension.
func guessFormatFromExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".srt":
		return "srt"
	case ".sub":
		return "sub"
	case ".vtt":
		return "vtt"
	case ".ass":
		return "ass"
	case ".ssa":
		return "ssa"
	case ".idx":
		return "idx"
	case ".sup":
		return "sup"
	default:
		return "unknown"
	}
}

func (s *Scanner) posterURL(posterPath string, size string) string {
	return "https://image.tmdb.org/t/p/" + size + posterPath
}

func (s *Scanner) computeFingerprint(share *smb2.Share, filePath string, fileSize int64, modTime time.Time) (string, error) {
	h := smb.SHA256()
	hashStr, err := smb.HashFile(share, filePath, h)
	if err != nil {
		return "", fmt.Errorf("hash file: %w", err)
	}

	data := fmt.Sprintf("%s|%d|%d|%s", filePath, fileSize, modTime.Unix(), hashStr)
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:]), nil
}

// detectFromFilename removed — replaced by parser.ParseFilename which strips quality/release-group metadata.

// insertAssetsTx records the generated assets for a version.
//
// The assets table references movie_versions(id) through a NOT NULL foreign key,
// so this must run after InsertVersionTx has produced the version ID. Passing a
// movie ID here silently violates the constraint and loses every asset row.
func insertAssetsTx(tx *sql.Tx, versionID int64, coverPath, thumbLow, thumbHigh string, framePaths []string) error {
	type asset struct {
		typ  string
		path string
	}

	assets := make([]asset, 0, 3+len(framePaths))
	if coverPath != "" {
		assets = append(assets, asset{typ: "cover", path: coverPath})
	}
	if thumbLow != "" {
		assets = append(assets, asset{typ: "thumbnail_low", path: thumbLow})
	}
	if thumbHigh != "" {
		assets = append(assets, asset{typ: "thumbnail_high", path: thumbHigh})
	}
	for _, fp := range framePaths {
		if fp != "" {
			assets = append(assets, asset{typ: "frame", path: fp})
		}
	}

	for _, a := range assets {
		width, height, size, sum, err := describeAsset(a.path)
		if err != nil {
			return fmt.Errorf("describe %s asset %q: %w", a.typ, a.path, err)
		}
		if err := db.InsertAssetTx(tx, versionID, a.typ, a.path, width, height, size, sum); err != nil {
			return fmt.Errorf("insert %s asset %q: %w", a.typ, a.path, err)
		}
	}
	return nil
}

// describeAsset measures a generated asset on disk: pixel dimensions (when the
// file is a decodable image), byte size, and SHA256 of its contents.
func describeAsset(path string) (width, height, size int, sha256Hex string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, 0, "", fmt.Errorf("stat: %w", err)
	}
	if info.IsDir() {
		return 0, 0, 0, "", fmt.Errorf("%s is a directory", path)
	}
	size = int(info.Size())

	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, "", fmt.Errorf("open: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return 0, 0, 0, "", fmt.Errorf("hash: %w", err)
	}
	sha256Hex = hex.EncodeToString(h.Sum(nil))

	// Dimensions are best-effort: frames may be encoded in formats the standard
	// library cannot decode, in which case size and hash still identify the file.
	if _, err := f.Seek(0, io.SeekStart); err == nil {
		if cfg, _, decErr := image.DecodeConfig(f); decErr == nil {
			width, height = cfg.Width, cfg.Height
		}
	}

	return width, height, size, sha256Hex, nil
}

// audioTracksJSON serialises audio stream descriptions for the version row.
func audioTracksJSON(streams []analyzer.StreamInfo) string {
	if len(streams) == 0 {
		return ""
	}

	type track struct {
		Index         int     `json:"index"`
		Codec         string  `json:"codec"`
		Channels      int     `json:"channels"`
		ChannelLayout string  `json:"channel_layout,omitempty"`
		SampleRate    int     `json:"sample_rate,omitempty"`
		Bitrate       int64   `json:"bitrate,omitempty"`
		Framerate     float64 `json:"framerate,omitempty"`
		Language      string  `json:"language"`
		Title         string  `json:"title,omitempty"`
		Default       bool    `json:"default"`
		Forced        bool    `json:"forced"`
		DurationSecs  float64 `json:"duration_seconds,omitempty"`
	}

	tracks := make([]track, 0, len(streams))
	for _, s := range streams {
		lang := s.Language
		if lang == "" {
			lang = "und"
		}
		tracks = append(tracks, track{
			Index:         s.Index,
			Codec:         s.CodecName,
			Channels:      s.Channels,
			ChannelLayout: s.ChannelLayout,
			SampleRate:    s.SampleRate,
			Bitrate:       s.Bitrate,
			Framerate:     s.Framerate,
			Language:      lang,
			Title:         s.Title,
			Default:       s.DefaultTrack,
			Forced:        s.ForcedTrack,
			DurationSecs:  s.DurationSeconds,
		})
	}

	encoded, err := json.Marshal(tracks)
	if err != nil {
		slog.Warn("marshal audio tracks failed", "error", err)
		return ""
	}
	return string(encoded)
}

// subtitleTracksJSON serialises embedded subtitle stream descriptions.
func subtitleTracksJSON(streams []analyzer.StreamInfo) string {
	if len(streams) == 0 {
		return ""
	}

	type track struct {
		Index    int    `json:"index"`
		Codec    string `json:"codec"`
		Language string `json:"language"`
		Title    string `json:"title,omitempty"`
		Default  bool   `json:"default"`
		Forced   bool   `json:"forced"`
	}

	tracks := make([]track, 0, len(streams))
	for _, s := range streams {
		lang := s.Language
		if lang == "" {
			lang = "und"
		}
		tracks = append(tracks, track{
			Index:    s.Index,
			Codec:    s.CodecName,
			Language: lang,
			Title:    s.Title,
			Default:  s.DefaultTrack,
			Forced:   s.ForcedTrack,
		})
	}

	encoded, err := json.Marshal(tracks)
	if err != nil {
		slog.Warn("marshal subtitle tracks failed", "error", err)
		return ""
	}
	return string(encoded)
}

// insertStreamsTx persists every stream of an analysed version.
func insertStreamsTx(tx *sql.Tx, versionID int64, analysis *analyzer.VideoAnalysis) error {
	rows := make([]db.VideoStreamRow, 0,
		1+len(analysis.AudioStreams)+len(analysis.SubtitleStreams))

	appendStream := func(s analyzer.StreamInfo, streamType string) {
		lang := s.Language
		if lang == "" {
			lang = "und"
		}
		tags := ""
		if len(s.Tags) > 0 {
			if encoded, err := json.Marshal(s.Tags); err == nil {
				tags = string(encoded)
			}
		}
		rows = append(rows, db.VideoStreamRow{
			VersionID:       versionID,
			StreamIndex:     s.Index,
			StreamType:      streamType,
			CodecName:       s.CodecName,
			CodecLongName:   s.CodecLongName,
			Profile:         s.Profile,
			Level:           s.Level,
			Width:           s.Width,
			Height:          s.Height,
			Bitrate:         s.Bitrate,
			Framerate:       s.Framerate,
			Channels:        s.Channels,
			ChannelLayout:   s.ChannelLayout,
			SampleRate:      s.SampleRate,
			Language:        lang,
			Title:           s.Title,
			DefaultTrack:    s.DefaultTrack,
			ForcedTrack:     s.ForcedTrack,
			HearingImpaired: s.HearingImpaired,
			PixFmt:          s.PixFmt,
			ColorSpace:      s.ColorSpace,
			ColorPrimaries:  s.ColorPrimaries,
			ColorTransfer:   s.ColorTransfer,
			HDRType:         s.HDRType,
			DurationSeconds: s.DurationSeconds,
			Tags:            tags,
		})
	}

	if analysis.VideoStream != nil {
		appendStream(*analysis.VideoStream, "video")
	}
	for _, s := range analysis.AudioStreams {
		appendStream(s, "audio")
	}
	for _, s := range analysis.SubtitleStreams {
		appendStream(s, "subtitle")
	}

	for _, row := range rows {
		if err := db.InsertVideoStreamTx(tx, row); err != nil {
			return err
		}
	}
	return nil
}

func parseYear(s string) int {
	var y int
	_, err := fmt.Sscanf(s, "%d", &y)
	if err != nil {
		return 0
	}
	return y
}

// opencvCrossCheck attempts a deterministic identification of an ambiguous
// video file by probing its stream metadata with ffprobe (or an OpenCV CLI
// tool). It returns (title, year, confidence) if it can make a confident
// identification from metadata, or ("", 0, 0) if inconclusive.
func opencvCrossCheck(filePath string) (string, int, float64) {
	// Try ffprobe first (readily available, deterministic).
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries",
		"format_tags=title:format_tags=comment", "-of", "default=noprint_wrappers=1:nokey=1", filePath).Output()
	if err != nil {
		return "", 0, 0
	}
	tag := strings.TrimSpace(string(out))
	if tag == "" {
		return "", 0, 0
	}

	// Try to parse title and optional year from metadata tag.
	parts := strings.Fields(tag)
	year := 0
	confidence := 0.6
	var titleParts []string
	for _, p := range parts {
		if len(p) == 4 {
			if y := parseYear(p); y > 1900 && y < 2100 {
				year = y
				confidence = 0.75
				continue
			}
		}
		titleParts = append(titleParts, p)
	}
	title := strings.TrimSpace(strings.Join(titleParts, " "))
	if title == "" && year == 0 {
		return "", 0, 0
	}
	return title, year, confidence
}

func detectQuality(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "4k") || strings.Contains(lower, "2160p"):
		return "4K"
	case strings.Contains(lower, "1080p"):
		return "1080p"
	case strings.Contains(lower, "720p"):
		return "720p"
	case strings.Contains(lower, "bluray") || strings.Contains(lower, "blu-ray") || strings.Contains(lower, "bdrip"):
		return "BluRay"
	case strings.Contains(lower, "dvdrip") || strings.Contains(lower, "dvd"):
		return "DVD"
	default:
		return "Unknown"
	}
}

func isVideoFile(name string, extensions []string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, e := range extensions {
		if ext == strings.ToLower(e) {
			return true
		}
	}
	return false
}
