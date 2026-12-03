package scanner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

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

	// skips records files this run refused to catalogue, by reason.
	skips skipLedger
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

// videoWorkItem is one video file handed from the directory producer to a worker.
type videoWorkItem struct {
	path    string
	size    int64
	modTime time.Time
}

// defaultMaxWorkers caps the per-endpoint worker pool when scanner.worker_count
// is not set. Enrichment is dominated by network I/O (SMB reads, ffprobe, HTTP
// provider calls), so a small pool already saturates the link without burying
// the single LLM slot in queued work.
const defaultMaxWorkers = 8

// defaultMaxListings caps concurrent SMB directory listings when the endpoint
// does not set max_concurrent_listings.
const defaultMaxListings = 8

// scanWorkerCount resolves the worker pool size for one endpoint:
// scanner.worker_count wins when set, otherwise min(defaultMaxWorkers, NumCPU).
func (s *Scanner) scanWorkerCount() int {
	if workers := s.cfg.Scanner.WorkerCount; workers > 0 {
		return workers
	}
	workers := runtime.NumCPU()
	if workers > defaultMaxWorkers {
		workers = defaultMaxWorkers
	}
	return max(workers, 1)
}

// listingWorkerCount resolves how many directory listings may run at once.
func (s *Scanner) listingWorkerCount(ep config.Endpoint) int {
	if listings := ep.MaxConcurrentListings; listings > 0 {
		return listings
	}
	return defaultMaxListings
}

// runWorkerPool is a bounded producer/consumer pipeline.
//
// produce publishes work items on out and must return when the work (or ctx) is
// done; runWorkerPool owns the channel and closes it exactly once. Workers only
// exit after out is closed, so a producer blocked on a send is never abandoned:
// on cancellation workers keep draining out while skipping the actual work.
//
// A consume error is recorded but never stops the pool — one bad file must not
// abandon the rest of a library — and every goroutine is joined before return.
func runWorkerPool[T any](
	ctx context.Context,
	workers int,
	produce func(ctx context.Context, out chan<- T) error,
	consume func(ctx context.Context, item T) error,
) error {
	if workers < 1 {
		workers = 1
	}

	out := make(chan T, workers)

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	record := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			// Range until close: draining on cancellation keeps the producer
			// unblocked and guarantees no goroutine outlives runWorkerPool.
			for item := range out {
				if ctx.Err() != nil {
					continue
				}
				record(consume(ctx, item))
			}
		}()
	}

	produceErr := produce(ctx, out)
	close(out)
	wg.Wait()

	errMu.Lock()
	consumeErr := firstErr
	errMu.Unlock()

	switch {
	case produceErr != nil && consumeErr != nil:
		return errors.Join(produceErr, consumeErr)
	case produceErr != nil:
		return produceErr
	default:
		return consumeErr
	}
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

	// Reclaim movies left behind by an interrupted run: a scan killed between
	// the movie transaction and the version transaction leaves a movie with no
	// version, which nothing can reference and which would otherwise linger.
	if removed, err := db.DeleteOrphanMovies(s.database); err != nil {
		slog.Warn("orphan movie reconciliation failed", "error", err)
	} else if removed > 0 {
		slog.Info("reclaimed movies left by an interrupted run", "count", removed)
	}

	// SIGINT/SIGTERM cancels the walk; in-flight files abort through ctx, the
	// worker pools drain, and every goroutine is joined before Scan returns.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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
			if err := s.scanEndpoint(ctx, endpoint, rescanOnly); err != nil {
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

	// Reconcile orphans again: a movie committed by phase 1 whose version write
	// failed leaves an unreachable row. Doing this only at scan start would leave it
	// until the next run, so close the window within this scan.
	if removed, err := db.DeleteOrphanMovies(s.database); err != nil {
		slog.Warn("post-scan orphan reconciliation failed", "error", err)
	} else if removed > 0 {
		slog.Info("reclaimed movie rows left by failed writes", "count", removed)
	}

	discSkipped, unidentifiedSkipped := s.skipCounts()
	unchangedSkipped := s.unchangedCount()
	if ctx.Err() != nil {
		slog.Warn("scan interrupted", "processed", s.processedCount(),
			"skipped_disc_internal", discSkipped, "skipped_unidentified", unidentifiedSkipped,
			"skipped_unchanged", unchangedSkipped)
	} else {
		slog.Info("scan complete", "processed", s.processedCount(),
			"skipped_disc_internal", discSkipped, "skipped_unidentified", unidentifiedSkipped,
			"skipped_unchanged", unchangedSkipped)
	}
	return firstErr
}

// processedCount returns how many video files this run has dispatched.
func (s *Scanner) processedCount() int {
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	return s.filesProcessed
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
	roots := dedupePaths(divDirs)
	if len(roots) == 0 {
		roots = []string{startPath}
	}

	// One bounded pipeline per endpoint: a producer walks directories (listings
	// bounded by max_concurrent_listings) and a worker pool enriches each video
	// file. Division directories are just multiple producer roots, so a library
	// with one deep tree and one flat tree both saturate the same worker count.
	workers := s.scanWorkerCount()
	listings := s.listingWorkerCount(ep)
	slog.Info("scanning endpoint pipeline", "id", ep.ID, "workers", workers,
		"listings", listings, "roots", len(roots))

	return runWorkerPool(ctx, workers,
		func(ctx context.Context, out chan<- videoWorkItem) error {
			return s.produceVideoFiles(ctx, share, roots, listings, out)
		},
		func(ctx context.Context, item videoWorkItem) error {
			count := s.recordProcessed()
			if count%10 == 0 {
				slog.Info("scan progress", "files_processed", count, "path", item.path)
			}
			if err := s.processVideoFile(ctx, ep, share, item.path, item.size, item.modTime, rescanOnly); err != nil {
				slog.Warn("failed to process video file", "path", item.path, "error", err)
			}
			return nil
		},
	)
}

// recordProcessed increments the run counter and returns the new total.
func (s *Scanner) recordProcessed() int {
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	s.filesProcessed++
	return s.filesProcessed
}

// dedupePaths removes duplicate roots while preserving order, so overlapping
// division directories cannot dispatch the same file twice.
func dedupePaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	unique := make([]string, 0, len(paths))
	for _, path := range paths {
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		unique = append(unique, path)
	}
	return unique
}

// produceVideoFiles walks every directory under roots breadth-first and emits
// each video file exactly once.
//
// Directory listings within one level run with bounded parallelism
// (max_concurrent_listings); the level is joined before descending so memory
// stays proportional to a single level rather than the whole tree. A visited
// set guarantees a directory is enqueued once even if the share exposes cycles
// or overlapping roots, which is what keeps the work list exactly-once.
func (s *Scanner) produceVideoFiles(ctx context.Context, share *smb2.Share, roots []string, listings int, out chan<- videoWorkItem) error {
	if listings < 1 {
		listings = 1
	}

	visited := make(map[string]struct{}, len(roots))
	frontier := make([]string, 0, len(roots))
	for _, root := range roots {
		if _, ok := visited[root]; ok {
			continue
		}
		visited[root] = struct{}{}
		frontier = append(frontier, root)
	}

	sem := make(chan struct{}, listings)
	// results is sized to the whole level so a goroutine finishing after
	// cancellation can always deliver without blocking.
	results := make(chan []string, len(frontier))

	for len(frontier) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}

		var wg sync.WaitGroup

		for _, dir := range frontier {
			if err := ctx.Err(); err != nil {
				wg.Wait()
				return err
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				wg.Wait()
				return ctx.Err()
			}

			wg.Add(1)
			go func(dir string) {
				var subdirs []string
				defer wg.Done()
				defer func() { <-sem }()
				defer func() { results <- subdirs }()
				subdirs = s.emitVideosInDir(ctx, share, dir, out)
			}(dir)
		}
		wg.Wait()
		close(results)

		frontier = frontier[:0]
		for subdirs := range results {
			for _, subdir := range subdirs {
				if _, ok := visited[subdir]; ok {
					continue
				}
				visited[subdir] = struct{}{}
				frontier = append(frontier, subdir)
			}
		}
		results = make(chan []string, len(frontier))
	}

	return nil
}

// emitVideosInDir lists one directory, sends every video file to out, and
// returns the subdirectories to descend into. An unreadable directory is logged
// and skipped, matching the previous behaviour of continuing the walk.
func (s *Scanner) emitVideosInDir(ctx context.Context, share *smb2.Share, dir string, out chan<- videoWorkItem) []string {
	entries, err := smb.ListDir(share, dir)
	if err != nil {
		slog.Warn("failed to list directory", "path", dir, "error", err)
		return nil
	}

	var subdirs []string
	for _, entry := range entries {
		fullPath := filepath.Join(dir, entry.Name)
		if entry.IsDir {
			subdirs = append(subdirs, fullPath)
			continue
		}
		if !isVideoFile(entry.Name, s.cfg.Scanner.VideoExtensions) {
			continue
		}

		item := videoWorkItem{path: fullPath, size: entry.Size, modTime: entry.ModTime}
		select {
		case out <- item:
		case <-ctx.Done():
			return subdirs
		}
	}

	return subdirs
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

// skipKind names why a video file was refused a catalogue row.
type skipKind string

const (
	// skipDiscInternal marks a file that is internal to a Blu-ray/DVD disc
	// structure (BDMV/STREAM/*.m2ts, VIDEO_TS/*.VOB, ...). Those files are
	// chunks and metadata of one feature, not films in their own right.
	skipDiscInternal skipKind = "disc_internal"
	// skipUnidentified marks a file whose identification is unusable: a numeric
	// or empty title, or a year nothing could corroborate.
	skipUnidentified skipKind = "unidentified"
	// skipUnchanged marks a file that is already catalogued with an identical fingerprint.
	//
	// It is not a refusal: the file is in the catalogue and simply needs no work. It is
	// counted anyway because a scan that reports only what it processed and refused leaves
	// an operator unable to account for every file - which is how a correctly skipped file
	// reads as a mystery.
	skipUnchanged skipKind = "unchanged"
)

// skipLedger counts refused files per reason and remembers which disc
// directories have already been reported, so a Blu-ray tree with hundreds of
// STREAM chunks logs its reason once per disc instead of once per chunk.
type skipLedger struct {
	mu       sync.Mutex
	counts   map[skipKind]int
	reported map[string]struct{}
}

// recordSkip counts one refused file and logs it once per disc directory.
func (s *Scanner) recordSkip(kind skipKind, path, detail string) {
	s.skips.mu.Lock()
	if s.skips.counts == nil {
		s.skips.counts = make(map[skipKind]int, 2)
	}
	s.skips.counts[kind]++
	total := s.skips.counts[kind]

	discDir := ""
	firstInDiscDir := true
	if kind == skipDiscInternal {
		discDir, _ = discInternalRoot(path)
		if s.skips.reported == nil {
			s.skips.reported = make(map[string]struct{})
		}
		if _, seen := s.skips.reported[discDir]; seen {
			firstInDiscDir = false
		} else {
			s.skips.reported[discDir] = struct{}{}
		}
	}
	s.skips.mu.Unlock()

	switch {
	case kind == skipDiscInternal && firstInDiscDir:
		slog.Info("skipping disc-internal stream", "path", path, "disc_dir", discDir,
			"reason", string(kind), "skipped_so_far", total)
	case kind == skipDiscInternal:
		slog.Debug("skipping disc-internal stream", "path", path, "disc_dir", discDir,
			"reason", string(kind), "skipped_so_far", total)
	default:
		slog.Warn("skipping unidentifiable video file", "path", path,
			"reason", string(kind), "detail", detail, "skipped_so_far", total)
	}
}

// recordUnchanged counts a file skipped because it is already catalogued unchanged.
//
// Deliberately not routed through recordSkip: that logs at Warn for refused files, and
// hundreds of unchanged files per scan is normal, not a warning.
func (s *Scanner) recordUnchanged(path string) {
	s.skips.mu.Lock()
	if s.skips.counts == nil {
		s.skips.counts = make(map[skipKind]int, 3)
	}
	s.skips.counts[skipUnchanged]++
	total := s.skips.counts[skipUnchanged]
	s.skips.mu.Unlock()

	slog.Debug("file already catalogued unchanged, skipping", "path", path, "skipped_so_far", total)
}

// skipCounts reports how many files this run refused, by reason.
//
// Unchanged files are deliberately not part of this: they were not refused, and mixing the
// two would change the meaning of an existing, relied-upon signal. See unchangedCount.
func (s *Scanner) skipCounts() (discInternal, unidentified int) {
	s.skips.mu.Lock()
	defer s.skips.mu.Unlock()
	return s.skips.counts[skipDiscInternal], s.skips.counts[skipUnidentified]
}

// unchangedCount reports how many files were already catalogued with an identical
// fingerprint. It answers "where did the rest of my files go?" without pretending they were
// refused.
func (s *Scanner) unchangedCount() int {
	s.skips.mu.Lock()
	defer s.skips.mu.Unlock()
	return s.skips.counts[skipUnchanged]
}

// discStructureDirs are the directory names a Blu-ray or DVD rip uses for its
// internal structure. A video file inside one of them is a chunk of the disc,
// not a film.
var discStructureDirs = map[string]struct{}{
	"BDMV":        {},
	"VIDEO_TS":    {},
	"AUDIO_TS":    {},
	"CERTIFICATE": {},
	"HVDVD_TS":    {},
}

// discInternalRoot reports the disc-structure directory that contains path, and
// whether the path is inside one at all.
//
// Only directory segments are inspected — never the file name or extension — so
// a legitimate standalone rip (Some.Film.2020.m2ts outside a BDMV tree, or a
// file whose *name* merely contains "bdmv") is still catalogued. The disc's own
// folder remains a normal directory, which is why the disc root can still be
// named as a film by the usual logic.
func discInternalRoot(path string) (string, bool) {
	segments := strings.Split(strings.ReplaceAll(path, "\\", "/"), "/")
	// The final segment is the file name, so stop before it.
	for i := 0; i < len(segments)-1; i++ {
		if _, ok := discStructureDirs[strings.ToUpper(segments[i])]; ok {
			return strings.Join(segments[:i+1], "/"), true
		}
	}
	return "", false
}

// shouldSkipDiscInternal reports whether path is internal to a disc structure.
func shouldSkipDiscInternal(path string) bool {
	_, ok := discInternalRoot(path)
	return ok
}

const (
	// earliestFilmYear is the first year a motion picture could have been made;
	// it anchors the plausible range so a stray number cannot become a year.
	earliestFilmYear = 1888
	// maxFilmYearAhead allows upcoming releases to keep a real year.
	maxFilmYearAhead = 2
	// minTitlePrintables is the shortest title that can identify a film.
	minTitlePrintables = 2
)

// validFilmYear reports whether year is a plausible release year.
func validFilmYear(year int, now time.Time) bool {
	return year >= earliestFilmYear && year <= now.Year()+maxFilmYearAhead
}

// printableRuneCount counts printable characters, so a title of invisible or
// control characters is treated as empty rather than as a title.
func printableRuneCount(s string) int {
	count := 0
	for _, r := range s {
		if unicode.IsPrint(r) {
			count++
		}
	}
	return count
}

// numericOnlyTitle reports whether a title carries no words at all: digits with
// optional separators ("00001", "1917"). Disc chunk names and file names the
// parser could not resolve look like this.
func numericOnlyTitle(title string) bool {
	sawDigit := false
	for _, r := range title {
		switch {
		case unicode.IsDigit(r):
			sawDigit = true
		case unicode.IsSpace(r), r == '.', r == '-', r == '_', r == '\'', r == '"':
			// Separators carry no title information.
		default:
			return false
		}
	}
	return sawDigit
}

// usableSearchTitle reports whether a parsed title is worth a provider lookup.
func usableSearchTitle(title string) bool {
	trimmed := strings.TrimSpace(title)
	if printableRuneCount(trimmed) < minTitlePrintables {
		return false
	}
	return !numericOnlyTitle(trimmed)
}

// identificationProblem reports why an identification must not be written as a
// catalogue row, or "" when it is good enough to store.
//
// A catalogue row claims that this file is a particular film. A numeric-only
// title with year 0 (a disc chunk, or a file name the parser could not resolve)
// makes that claim falsely, so skipping is preferred over storing a lie. A
// numeric title with a plausible year is still allowed when a provider
// identified the film, because "1917" is a real title.
func identificationProblem(title string, year int, providerIdentified bool, now time.Time) string {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return "title is empty"
	}
	if printableRuneCount(trimmed) < minTitlePrintables {
		return fmt.Sprintf("title %q is shorter than %d printable characters", trimmed, minTitlePrintables)
	}
	if numericOnlyTitle(trimmed) && !providerIdentified {
		return fmt.Sprintf("title %q is purely numeric and no provider identified the film", trimmed)
	}
	if year == 0 {
		return "year is zero and no year could be resolved"
	}
	if !validFilmYear(year, now) && !providerIdentified {
		return fmt.Sprintf("year %d is outside %d..%d and no provider identified the film",
			year, earliestFilmYear, now.Year()+maxFilmYearAhead)
	}
	return ""
}

// parsedIdentificationProblem is the cheap half of the identification rule, run
// on the filename alone before any SMB read, ffprobe run or provider lookup.
//
// It fires only when the parse offers no usable search key at all — neither a
// title worth searching nor a plausible year — so a usable title is always
// looked up, and a numeric title with a real year (1917 (2019)) is too.
func parsedIdentificationProblem(title string, year int, now time.Time) string {
	if usableSearchTitle(title) || validFilmYear(year, now) {
		return ""
	}
	return fmt.Sprintf("filename %q yields neither a usable title nor a plausible year", strings.TrimSpace(title))
}

func (s *Scanner) processVideoFile(ctx context.Context, ep config.Endpoint, share *smb2.Share, filePath string, fileSize int64, modTime time.Time, rescanOnly bool) error {
	slog.Debug("processing video file", "path", filePath)

	// Refuse files that cannot honestly be catalogued before paying for an SMB
	// read, an ffprobe run and provider lookups. Disc internals are logged once
	// per disc; unusable filenames are logged per file because there are few.
	if discDir, ok := discInternalRoot(filePath); ok {
		s.recordSkip(skipDiscInternal, filePath, "inside "+discDir)
		return nil
	}

	// Deterministic detection: parse title from filename.
	parsed := parser.ParseFilename(filepath.Base(filePath), filepath.Dir(filePath))
	if problem := parsedIdentificationProblem(parsed.Title, parsed.Year, time.Now()); problem != "" {
		s.recordSkip(skipUnidentified, filePath, problem)
		return nil
	}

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
				s.recordUnchanged(filePath)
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
			s.recordUnchanged(filePath)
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

	// Deterministic detection already parsed the filename above; the resolved
	// identification starts there and is replaced if a richer source wins.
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
		movie, err = s.enrichMovie(ctx, parsed, analysis)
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
			movie, err = s.enrichMovie(ctx, parsed, analysis)
			if err != nil {
				slog.Warn("metadata enrichment failed for OpenCV title", "title", title, "error", err)
				movie = &metadata.Movie{CanonicalTitle: title, Year: year}
			}
		} else {
			// Ambiguous — use LLM only (sequential, with fallback)
			s.llmMu.Lock()
			var ident *llm.IdentificationResult
			var identErr error
			if s.llm == nil {
				identErr = errors.New("no LLM client configured")
			} else {
				ident, identErr = s.llm.IdentifyMovie(fmt.Sprintf("Identify the movie from this filename: %s", filepath.Base(filePath)))
			}
			s.llmMu.Unlock()
			if identErr != nil {
				slog.Warn("LLM identification failed", "path", filePath, "error", identErr)
				movie = &metadata.Movie{CanonicalTitle: title, Year: year}
			} else {
				usedLLM = true
				parsed := &parser.ParsedFilename{Title: ident.Title, Year: ident.Year, Confidence: confidence}
				movie, err = s.enrichMovie(ctx, parsed, analysis)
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

	// Final gate: never write a catalogue row that is provably a lie. This runs
	// after enrichment because a provider match is what turns a numeric or
	// year-less filename into a genuine identification.
	providerIdentified := movie.TMDBID > 0 || movie.IMDBID != "" || movie.TVDBID > 0
	if problem := identificationProblem(movie.CanonicalTitle, movie.Year, providerIdentified, time.Now()); problem != "" {
		s.recordSkip(skipUnidentified, filePath, problem)
		return nil
	}

	// Phase 1 — short transaction: upsert the canonical movie so we have an ID.
	// Asset generation must NOT run inside this transaction: holding the SQLite
	// write lock across cover downloads and ffmpeg starves provider-health
	// writers and produced SQLITE_BUSY warnings.
	movieRow := movieRowFromMovie(movie)
	movieID, err := s.upsertMovie(ctx, movieRow)
	if err != nil {
		return fmt.Errorf("upsert movie: %w", err)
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

	// Track subtitles for this version
	var subtitleLangs strings.Builder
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
		if share == nil {
			// Without a share there are no sibling files to probe; the catalogue
			// write itself does not depend on them.
			break
		}
		subPath := filepath.Join(dirPath, baseName+ext)
		exists, err := smb.FileExists(share, subPath)
		if err != nil {
			slog.Warn("subtitle existence check failed", "path", subPath, "error", err)
			continue
		}
		if exists {
			subtitlePaths = append(subtitlePaths, subPath)
			lang := guessLanguageFromExt(ext)
			if subtitleLangs.Len() > 0 {
				subtitleLangs.WriteString(",")
			}
			subtitleLangs.WriteString(lang)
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
		SubtitleLanguages: subtitleLangs.String(),
		CoverPath:         coverPath,
		ThumbnailLowPath:  thumbLow,
		ThumbnailHighPath: thumbHigh,
		FramePaths:        strings.Join(framePaths, ","),
		Fingerprint:       fingerprint,
		// Deliberately not "complete": the version row is created before its
		// streams, assets and subtitles are written, so claiming completion here
		// leaves a half-built version that a rescan would then skip forever once
		// a later stage failed. Phase 3 flips this to complete.
		ProcessingStatus: "pending",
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

	// Phase 2 — short transaction: create the version so we have a version ID.
	// Frames must be keyed by version, not by movie: two releases of the same film
	// are separate versions and must not share a frames directory.
	var versionID int64
	if err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		// Replace, never append: an interrupted run leaves a 'pending' row for this
		// file, and reprocessing used to add a second row instead of reusing it.
		if replaced, err := db.DeleteVersionDataForFileTx(tx, movieID, filePath); err != nil {
			return fmt.Errorf("replace existing version: %w", err)
		} else if replaced > 0 {
			slog.Debug("replacing existing version rows for file", "path", filePath, "count", replaced)
		}

		id, err := db.InsertVersionTx(tx, versionRow)
		if err != nil {
			return fmt.Errorf("insert version: %w", err)
		}
		versionID = id
		return nil
	}); err != nil {
		return err
	}

	// Frames are extracted outside any transaction: ffmpeg reads the film through
	// the loopback Range server, so nothing is downloaded or buffered in memory,
	// and the SQLite write lock is not held during the extraction.
	if s.cfg.Assets.GenerateVideoThumbnails && share != nil {
		mediaURL, stopMedia, serveErr := analyzer.ServeMedia(share, filePath, fileSize)
		if serveErr != nil {
			slog.Warn("expose video for frame extraction failed", "path", filePath, "error", serveErr)
		} else {
			framePaths, err = s.ast.GenerateFrames(int(versionID), mediaURL)
			stopMedia()
			if err != nil {
				slog.Warn("frame generation failed", "path", filePath, "error", err)
			}
		}
	}

	// Phase 3 — short transaction: streams, assets, subtitles, scan state.
	if err := s.withWriteTx(ctx, func(tx *sql.Tx) error {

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

		// Insert subtitle rows linking to version and movie.
		for _, sub := range pendingSubtitles {
			subID, err := db.InsertSubtitleTx(tx, versionID, movieID, sub.lang, sub.path, sub.format)
			if err != nil {
				slog.Warn("subtitle insert failed", "path", sub.path, "error", err)
				continue
			}
			if err := db.InsertSubtitleVersionMatchTx(tx, subID, versionID, 1.0, "filename_match"); err != nil {
				slog.Warn("subtitle version match insert failed", "path", sub.path, "error", err)
			}
		}

		// Record scan state so the next rescan can skip this file.
		if err := db.UpsertScanStateTx(tx, dirPath, filePath, fingerprint); err != nil {
			return fmt.Errorf("upsert scan state: %w", err)
		}

		// Local artwork lives on the movie row; the paths only exist now.
		if err := db.UpdateMovieLocalArtworkTx(tx, movieID, coverPath, "", "", "", ""); err != nil {
			slog.Warn("local artwork update failed", "path", filePath, "error", err)
		}

		// total_versions is derived, never incremented, so rescans cannot drift.
		if err := db.RefreshTotalVersionsTx(tx, movieID); err != nil {
			return fmt.Errorf("refresh total_versions: %w", err)
		}

		// Only now is the version genuinely complete: streams, assets, subtitles
		// and scan state are all committed in this same transaction.
		if err := db.UpdateProcessingStatusTx(tx, versionID, "complete"); err != nil {
			return fmt.Errorf("mark version complete: %w", err)
		}

		return nil
	}); err != nil {
		return err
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

// enrichMovie resolves provider metadata for one identification. A scanner
// built without an enricher behaves exactly like a failed enrichment, so every
// caller falls back to the parsed identification instead of dereferencing nil.
func (s *Scanner) enrichMovie(ctx context.Context, parsed *parser.ParsedFilename, analysis *analyzer.VideoAnalysis) (*metadata.Movie, error) {
	if s.meta == nil {
		return nil, errors.New("no metadata enricher configured")
	}
	return s.meta.Enrich(ctx, parsed, analysis)
}

func (s *Scanner) posterURL(posterPath, size string) string {
	// Idempotent: PosterPath may already be a fully-qualified URL.
	//
	// enrichArtwork stores GetBestPosterURL's output, which is
	// "https://image.tmdb.org/t/p/original/x.jpg". Blindly prefixing that again
	// produced ".../t/p/originalhttps://image.tmdb.org/t/p/original/x.jpg", which
	// 404s — silently losing cover art for every film enriched that way.
	if strings.HasPrefix(posterPath, "http://") || strings.HasPrefix(posterPath, "https://") {
		return posterPath
	}
	if posterPath == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/" + size + posterPath
}

func (s *Scanner) computeFingerprint(share *smb2.Share, filePath string, fileSize int64, modTime time.Time) (string, error) {
	if share == nil {
		return "", errors.New("no share to hash")
	}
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

// movieRowFromMovie maps every field the enricher produced onto the DB row.
//
// Previously only nine fields were copied, so poster paths, genres, cast, crew,
// keywords, tagline, runtime, certification, release dates and watch providers
// were silently dropped even though enrichment had resolved them.
func movieRowFromMovie(movie *metadata.Movie) db.MovieRow {
	status := movie.EnrichmentStatus
	if status == "" {
		if movie.TMDBID > 0 {
			status = "complete"
		} else {
			status = "partial"
		}
	}

	enrichedAt := movie.LastEnrichedAt
	if enrichedAt == "" {
		enrichedAt = time.Now().UTC().Format(time.RFC3339)
	}

	version := movie.EnrichmentVersion
	if version <= 0 {
		version = 1
	}

	row := db.MovieRow{
		CanonicalTitle:      movie.CanonicalTitle,
		OriginalTitle:       movie.OriginalTitle,
		AlternativeTitles:   encodeJSON(movie.AlternativeTitles),
		Year:                movie.Year,
		TMDBID:              movie.TMDBID,
		IMDBID:              movie.IMDBID,
		TVDBID:              movie.TVDBID,
		Plot:                movie.Plot,
		Tagline:             movie.Tagline,
		Language:            movie.Language,
		OriginCountry:       encodeJSON(movie.OriginCountry),
		Genres:              encodeJSON(movie.Genres),
		Keywords:            encodeJSON(movie.Keywords),
		Cast:                encodeJSON(movie.Cast),
		Crew:                encodeJSON(movie.Crew),
		Actors:              movie.Actors,
		ScoreIMDB:           movie.ScoreIMDB,
		ScoreRottenTomatoes: movie.ScoreRottenTomatoes,
		ScoreMetacritic:     movie.ScoreMetacritic,
		ScoreTMDb:           movie.ScoreTMDb,
		Runtime:             movie.Runtime,
		// Certification is filled from the country-keyed map below, not from Rating. It was
		// seeded with movie.Rating, which put a score like "6.6" in a column that holds age
		// ratings, and because the map lookup below is guarded on the field being empty, the
		// real certification never got a chance to replace it. Four lines, two bugs, visible as
		// 621 movies whose certification looked like an IMDb score.
		Certification:     "",
		ReleaseDates:      encodeJSON(movie.ReleaseDates),
		WatchProviders:    encodeJSON(movie.WatchProviders),
		PosterPath:        movie.PosterPath,
		BackdropPath:      movie.BackdropPath,
		LogoPath:          movie.LogoPath,
		ClearartPath:      movie.ClearartPath,
		DiscartPath:       movie.DiscartPath,
		EnrichmentStatus:  status,
		EnrichmentVersion: version,
		LastEnrichedAt:    enrichedAt,
		EnrichmentSources: encodeJSON(movie.EnrichmentSources),
		SubtitleLanguages: encodeJSON(movie.SubtitleLanguages),
		Quality:           movie.Quality,
	}

	// Certifications are keyed by country; keep the raw map for API consumers.
	if len(movie.Certifications) > 0 && row.Certification == "" {
		for _, country := range []string{"US", "GB", "RS", "DE", "FR"} {
			if cert, ok := movie.Certifications[country]; ok && cert != "" {
				row.Certification = cert
				break
			}
		}
	}

	return row
}

// encodeJSON marshals a value for a JSON-typed column, returning "" for empty
// input so the column stays NULL rather than holding "null".
func encodeJSON(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case []string:
		if len(value) == 0 {
			return ""
		}
	case map[string][]string:
		if len(value) == 0 {
			return ""
		}
	case []metadata.CastMember:
		if len(value) == 0 {
			return ""
		}
	case []metadata.CrewMember:
		if len(value) == 0 {
			return ""
		}
	case []metadata.ReleaseDate:
		if len(value) == 0 {
			return ""
		}
	}

	encoded, err := json.Marshal(v)
	if err != nil {
		slog.Warn("encode JSON column failed", "error", err)
		return ""
	}
	return string(encoded)
}

// upsertMovie runs the movie upsert in its own short transaction.
func (s *Scanner) upsertMovie(ctx context.Context, row db.MovieRow) (int64, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()

	var lastErr error
	for attempt := 1; attempt <= writeRetryAttempts; attempt++ {
		tx, err := s.database.BeginTx(ctx, nil)
		if err != nil {
			if isBusyLock(err) && attempt < writeRetryAttempts {
				lastErr = err
				time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
				continue
			}
			return 0, fmt.Errorf("begin movie tx: %w", err)
		}

		id, upErr := db.UpsertMovieTx(tx, row)
		if upErr != nil {
			_ = tx.Rollback()
			if isBusyLock(upErr) && attempt < writeRetryAttempts {
				lastErr = upErr
				time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
				continue
			}
			return 0, fmt.Errorf("upsert movie: %w", upErr)
		}
		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			if isBusyLock(err) && attempt < writeRetryAttempts {
				lastErr = err
				time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
				continue
			}
			return 0, fmt.Errorf("commit movie tx: %w", err)
		}
		return id, nil
	}
	return 0, fmt.Errorf("upsert movie failed after %d attempts: %w", writeRetryAttempts, lastErr)
}

// isBusyLock reports whether err is SQLite lock contention (SQLITE_BUSY / 5).
//
// Write transactions are serialised in-process by dbMu, but provider-health updates
// share the same SQLite file and connection pool, so under a parallel scan a writer
// can still time out. Losing an entire file to a transient lock is not acceptable.
func isBusyLock(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

// writeRetryAttempts bounds how many times a contended write is retried.
const writeRetryAttempts = 5

// withWriteTx runs fn inside one short write transaction, serialised by dbMu.
//
// SQLite allows a single writer. Holding that lock across cover downloads and
// ffmpeg invocations starves every other writer (the provider-health updates),
// which is what produced SQLITE_BUSY warnings, so long work happens outside.
func (s *Scanner) withWriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()

	var lastErr error
	for attempt := 1; attempt <= writeRetryAttempts; attempt++ {
		tx, err := s.database.BeginTx(ctx, nil)
		if err != nil {
			if isBusyLock(err) && attempt < writeRetryAttempts {
				lastErr = err
				time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
				continue
			}
			return fmt.Errorf("begin tx: %w", err)
		}

		if runErr := fn(tx); runErr != nil {
			_ = tx.Rollback()
			if isBusyLock(runErr) && attempt < writeRetryAttempts {
				lastErr = runErr
				time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
				continue
			}
			return runErr
		}
		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			if isBusyLock(err) && attempt < writeRetryAttempts {
				lastErr = err
				time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
				continue
			}
			return fmt.Errorf("commit tx: %w", err)
		}
		return nil
	}
	return fmt.Errorf("write tx failed after %d attempts: %w", writeRetryAttempts, lastErr)
}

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
	// Defence in depth: asset paths are built by the asset manager, never from
	// user input, but a malformed path must not be able to reach outside the
	// assets tree. Reject anything that is not already clean and absolute.
	if path == "" {
		return 0, 0, 0, "", fmt.Errorf("empty asset path")
	}
	if !filepath.IsAbs(path) {
		return 0, 0, 0, "", fmt.Errorf("asset path %q is not absolute", path)
	}
	if cleaned := filepath.Clean(path); cleaned != path {
		return 0, 0, 0, "", fmt.Errorf("asset path %q is not clean", path)
	}
	if strings.Contains(path, "..") {
		return 0, 0, 0, "", fmt.Errorf("asset path %q escapes its root", path)
	}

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
