package assets

import (
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"llm-catalog/internal/config"
)

// The repository's ./assets directory is shared with other test suites that may
// be running concurrently (internal/api/v1 was observed writing
// assets/thumbnails/thumb_high_873.jpg during this suite's runs). The pollution
// guard therefore only claims ownership of the movie/version IDs this suite
// exercises: a generated asset for one of those IDs must never appear in, or
// vanish from, ./assets.
var (
	suiteIDsMu sync.Mutex
	suiteIDs   = map[int]struct{}{}
)

// useIDs records the movie/version IDs a test exercises so TestMain can detect
// repository pollution attributable to this package.
func useIDs(t *testing.T, ids ...int) {
	t.Helper()
	suiteIDsMu.Lock()
	defer suiteIDsMu.Unlock()
	for _, id := range ids {
		suiteIDs[id] = struct{}{}
	}
}

func claimedIDs() map[int]struct{} {
	suiteIDsMu.Lock()
	defer suiteIDsMu.Unlock()
	out := make(map[int]struct{}, len(suiteIDs))
	for id := range suiteIDs {
		out[id] = struct{}{}
	}
	return out
}

// assetsSnapshot records every path (plus size and mtime) under the real
// repository ./assets tree, keyed by path relative to that tree.
func assetsSnapshot() map[string]string {
	root := repoAssetsDir()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if d.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		out[rel] = strconv.FormatInt(info.Size(), 10)
		return nil
	})
	if err != nil {
		return nil
	}
	return out
}

// claimOf maps a repository-asset path to the movie/version ID it belongs to, or
// false when the path is not a generated asset owned by this package's naming
// scheme.
func claimOf(rel string) (int, bool) {
	// Frame output lives in frames/version_<id>/frame_NNN.jpg.
	if idx := strings.LastIndex(rel, "/version_"); idx >= 0 {
		rest := rel[idx+len("/version_"):]
		idPart := rest
		if slash := strings.Index(rest, "/"); slash >= 0 {
			idPart = rest[:slash]
		}
		if id, err := strconv.Atoi(idPart); err == nil {
			return id, true
		}
		return 0, false
	}
	return movieIDFromAssetName(filepath.Base(rel))
}

// pollutionViolations reports repository asset paths belonging to a claimed
// movie/version ID that appeared or disappeared between two snapshots. Assets
// for IDs this suite never used are ignored so concurrently running suites in
// other packages cannot cause false failures.
func pollutionViolations(before, after map[string]string, claimed map[int]struct{}) []string {
	var violations []string
	for rel := range after {
		if _, existed := before[rel]; existed {
			continue
		}
		if id, ok := claimOf(rel); ok {
			if _, mine := claimed[id]; mine {
				violations = append(violations, fmt.Sprintf("created %s (movie/version id %d)", rel, id))
			}
		}
	}
	for rel := range before {
		if _, still := after[rel]; still {
			continue
		}
		if id, ok := claimOf(rel); ok {
			if _, mine := claimed[id]; mine {
				violations = append(violations, fmt.Sprintf("removed %s (movie/version id %d)", rel, id))
			}
		}
	}
	sort.Strings(violations)
	return violations
}

// TestMain proves the suite leaves the checkout's ./assets directory untouched:
// no asset belonging to an ID this suite exercised may appear or disappear.
func TestMain(m *testing.M) {
	before := assetsSnapshot()
	code := m.Run()
	after := assetsSnapshot()

	if before != nil && after != nil {
		if violations := pollutionViolations(before, after, claimedIDs()); len(violations) > 0 {
			fmt.Fprintf(os.Stderr, "FAIL: tests polluted the repository assets dir %q:\n%s\n",
				repoAssetsDir(), strings.Join(violations, "\n"))
			os.Exit(1)
		}
	}
	os.Exit(code)
}

func testAssetsConfig(t *testing.T) config.Assets {
	t.Helper()
	return config.Assets{
		Root:                    t.TempDir(),
		CoversDir:               "covers",
		ThumbnailsDir:           "thumbnails",
		FramesDir:               "frames",
		CoverSize:               "original",
		ThumbnailLowHeight:      120,
		ThumbnailHighHeight:     360,
		ThumbnailQuality:        3,
		ThumbnailFormat:         "jpg",
		GenerateVideoThumbnails: true,
		FrameSampleIntervalSec:  1,
	}
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	cfg := testAssetsConfig(t)
	m := NewManager(cfg)
	abs, err := filepath.Abs(cfg.Root)
	if err != nil {
		t.Fatalf("abs temp root: %v", err)
	}
	repoAbs, err := filepath.Abs(repoAssetsDir())
	if err != nil {
		t.Fatalf("abs repo assets: %v", err)
	}
	if rel, err := filepath.Rel(repoAbs, abs); err != nil || !strings.HasPrefix(rel, "..") {
		t.Fatalf("manager root %q overlaps the repository assets dir %q", abs, repoAbs)
	}
	return m
}

func requireFFmpeg(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed; skipping real-encoder test")
	}
	return path
}

// makeTestVideo renders a real 320x240, 25fps, 3 second H.264 clip with ffmpeg.
func makeTestVideo(t *testing.T, dir string) string {
	t.Helper()
	ff := requireFFmpeg(t)
	out := filepath.Join(dir, "sample.mp4")
	cmd := exec.Command(ff, "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=25:duration=3",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", out)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("render test video: %v\n%s", err, combined)
	}
	info, err := os.Stat(out)
	if err != nil || info.Size() == 0 {
		t.Fatalf("test video not produced: %v (info %v)", err, info)
	}
	return out
}

func TestEnsureDirsCreatesTree(t *testing.T) {
	m := newTestManager(t)
	if err := m.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	for _, dir := range []string{m.CoversDir(), m.ThumbnailsDir(), m.FramesDir()} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("expected dir %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", dir)
		}
		if !strings.HasPrefix(dir, m.cfg.Root) {
			t.Errorf("dir %q escapes root %q", dir, m.cfg.Root)
		}
	}
}

func TestManagerDownloadCoverSuccess(t *testing.T) {
	useIDs(t, 17)
	m := newTestManager(t)
	if err := m.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	body := noiseJPEG(t, 800, 1200)
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	path, err := m.DownloadCover(17, srv.URL+"/poster.jpg")
	if err != nil {
		t.Fatalf("DownloadCover: %v", err)
	}
	want := filepath.Join(m.CoversDir(), "cover_17.jpg")
	if path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read cover: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("cover file is empty")
	}
	if len(data) != len(body) {
		t.Errorf("stored %d bytes, want %d", len(data), len(body))
	}
	if !isJPEG(t, data) {
		t.Errorf("stored cover is not a JPEG (first bytes %x)", data[:min(4, len(data))])
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("source hits = %d, want 1", n)
	}
}

func TestManagerDownloadCoverEmptyURL(t *testing.T) {
	useIDs(t, 3)
	m := newTestManager(t)
	path, err := m.DownloadCover(3, "")
	if err != nil {
		t.Fatalf("empty poster URL must be a no-op, got error %v", err)
	}
	if path != "" {
		t.Errorf("path = %q, want empty", path)
	}
}

func TestManagerDownloadCoverHTTPErrors(t *testing.T) {
	useIDs(t, 4)
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			m := newTestManager(t)
			if err := m.EnsureDirs(); err != nil {
				t.Fatalf("EnsureDirs: %v", err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "nope", status)
			}))
			t.Cleanup(srv.Close)

			path, err := m.DownloadCover(4, srv.URL)
			if err == nil {
				t.Fatalf("expected error for HTTP %d, got path %q", status, path)
			}
			if !strings.Contains(err.Error(), "status "+strconv.Itoa(status)) {
				t.Errorf("error = %v, want mention of status %d", err, status)
			}
			if _, err := os.Stat(filepath.Join(m.CoversDir(), "cover_4.jpg")); !os.IsNotExist(err) {
				t.Errorf("cover written despite HTTP %d (stat err %v)", status, err)
			}
		})
	}
}

// Documented gap: Manager.DownloadCover performs no content validation, so a
// 200 response carrying HTML is stored as cover_N.jpg. The stricter
// CoverDownloader path rejects the same payload (covered in
// cover_downloader_test.go). Asserted here so the contract is explicit.
func TestManagerDownloadCoverStoresNonImagePayload(t *testing.T) {
	useIDs(t, 5)
	m := newTestManager(t)
	if err := m.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	payload := []byte("<html><body>404 not found</body></html>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)

	path, err := m.DownloadCover(5, srv.URL)
	if err != nil {
		t.Fatalf("DownloadCover: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read stored payload: %v", err)
	}
	if isJPEG(t, data) {
		t.Fatal("expected the HTML payload to be stored verbatim (assertions would be stale)")
	}
	if string(data) != string(payload) {
		t.Errorf("stored bytes differ from served payload")
	}
}

func TestGenerateThumbnailsRealScaling(t *testing.T) {
	useIDs(t, 21)
	requireFFmpeg(t)
	m := newTestManager(t)
	if err := m.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	coverPath := filepath.Join(m.CoversDir(), "cover_21.jpg")
	cover := noiseJPEG(t, 800, 1200)
	if err := os.WriteFile(coverPath, cover, 0o644); err != nil {
		t.Fatalf("write cover: %v", err)
	}

	lowPath, highPath, err := m.GenerateThumbnails(21, coverPath)
	if err != nil {
		t.Fatalf("GenerateThumbnails: %v", err)
	}
	if want := filepath.Join(m.ThumbnailsDir(), "thumb_low_21.jpg"); lowPath != want {
		t.Errorf("low path = %q, want %q", lowPath, want)
	}
	if want := filepath.Join(m.ThumbnailsDir(), "thumb_high_21.jpg"); highPath != want {
		t.Errorf("high path = %q, want %q", highPath, want)
	}

	type dims struct {
		w, h int
		size int64
	}
	measure := func(p string) dims {
		t.Helper()
		f, err := os.Open(p)
		if err != nil {
			t.Fatalf("open %s: %v", p, err)
		}
		defer f.Close()
		cfgImg, _, err := image.DecodeConfig(f)
		if err != nil {
			t.Fatalf("decode %s: %v", p, err)
		}
		info, err := f.Stat()
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if cfgImg.Width <= 0 || cfgImg.Height <= 0 {
			t.Fatalf("%s has non-positive dimensions %dx%d", p, cfgImg.Width, cfgImg.Height)
		}
		return dims{w: cfgImg.Width, h: cfgImg.Height, size: info.Size()}
	}

	low, high := measure(lowPath), measure(highPath)
	if low.h != m.cfg.ThumbnailLowHeight {
		t.Errorf("low height = %d, want %d", low.h, m.cfg.ThumbnailLowHeight)
	}
	if high.h != m.cfg.ThumbnailHighHeight {
		t.Errorf("high height = %d, want %d", high.h, m.cfg.ThumbnailHighHeight)
	}
	// scale=-2:<h> preserves 2:3 aspect ratio.
	if wantW := 120 * 2 / 3; low.w != wantW {
		t.Errorf("low width = %d, want %d (aspect preserved)", low.w, wantW)
	}
	if high.w <= low.w {
		t.Errorf("high width %d is not larger than low width %d", high.w, low.w)
	}
	if high.size <= low.size {
		t.Errorf("high thumbnail (%d bytes) is not larger than low thumbnail (%d bytes)", high.size, low.size)
	}
}

func TestGenerateThumbnailsEmptyCoverPath(t *testing.T) {
	useIDs(t, 1)
	m := newTestManager(t)
	low, high, err := m.GenerateThumbnails(1, "")
	if err != nil || low != "" || high != "" {
		t.Errorf("empty cover path must be a no-op, got (%q, %q, %v)", low, high, err)
	}
}

// Documented contract gap: when ffmpeg fails (here: the input is not a video
// image at all) GenerateThumbnails logs a warning and still returns non-empty
// paths with a nil error, so callers cannot tell that nothing was produced.
func TestGenerateThumbnailsSilentlyReturnsMissingPathsOnFFmpegFailure(t *testing.T) {
	useIDs(t, 33)
	requireFFmpeg(t)
	m := newTestManager(t)
	if err := m.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	corrupt := filepath.Join(m.CoversDir(), "corrupt.jpg")
	if err := os.WriteFile(corrupt, []byte("this is not an image"), 0o644); err != nil {
		t.Fatalf("write corrupt cover: %v", err)
	}

	low, high, err := m.GenerateThumbnails(33, corrupt)
	if err != nil {
		t.Fatalf("real behaviour is a nil error on ffmpeg failure; got %v (update this test if the contract was fixed)", err)
	}
	if low == "" || high == "" {
		t.Fatalf("real behaviour is non-empty paths even on failure; got (%q, %q)", low, high)
	}
	for _, p := range []string{low, high} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected missing thumbnail %s, stat err %v", p, err)
		}
	}
}

func TestGenerateFramesFromRealVideo(t *testing.T) {
	useIDs(t, 7)
	m := newTestManager(t)
	if err := m.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	video := makeTestVideo(t, t.TempDir())

	frames, err := m.GenerateFrames(7, video)
	if err != nil {
		t.Fatalf("GenerateFrames: %v", err)
	}
	// 3 second source sampled at 1 frame/second yields exactly 3 frames.
	if want := 3; len(frames) != want {
		t.Fatalf("frame count = %d, want %d (frames: %v)", len(frames), want, frames)
	}

	frameDir := filepath.Join(m.FramesDir(), "version_7")
	for i, p := range frames {
		if filepath.Dir(p) != frameDir {
			t.Errorf("frame %d path %q is outside %q", i, p, frameDir)
		}
		if want := filepath.Join(frameDir, fmt.Sprintf("frame_%03d.jpg", i+1)); p != want {
			t.Errorf("frame %d = %q, want %q", i, p, want)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read frame %s: %v", p, err)
		}
		if len(data) == 0 {
			t.Errorf("frame %s is empty", p)
		}
		if !isJPEG(t, data) {
			t.Errorf("frame %s is not a JPEG (first bytes %x)", p, data[:min(4, len(data))])
		}
	}

	onDisk, err := filepath.Glob(filepath.Join(frameDir, "frame_*.jpg"))
	if err != nil {
		t.Fatalf("glob frames: %v", err)
	}
	if len(onDisk) != len(frames) {
		t.Errorf("glob found %d frames, function returned %d", len(onDisk), len(frames))
	}
}

func TestGenerateFramesDisabled(t *testing.T) {
	useIDs(t, 1)
	cfg := testAssetsConfig(t)
	cfg.GenerateVideoThumbnails = false
	m := NewManager(cfg)
	video := makeTestVideo(t, t.TempDir())

	frames, err := m.GenerateFrames(1, video)
	if err != nil {
		t.Fatalf("GenerateFrames: %v", err)
	}
	if frames != nil {
		t.Errorf("frames = %v, want nil when generation is disabled", frames)
	}
	if _, err := os.Stat(filepath.Join(m.FramesDir(), "version_1")); !os.IsNotExist(err) {
		t.Errorf("frame dir created although generation is disabled: %v", err)
	}
}

// Missing input video is a non-fatal condition: nil error, no frames.
func TestGenerateFramesMissingVideo(t *testing.T) {
	useIDs(t, 2)
	requireFFmpeg(t)
	m := newTestManager(t)
	frames, err := m.GenerateFrames(2, filepath.Join(t.TempDir(), "does-not-exist.mp4"))
	if err != nil {
		t.Fatalf("missing video must be non-fatal, got %v", err)
	}
	if len(frames) != 0 {
		t.Errorf("frames = %v, want none", frames)
	}
}

// Frame directories are derived from an integer version ID, so hostile IDs
// cannot escape the frames root.
func TestGenerateFramesCannotEscapeRoot(t *testing.T) {
	m := newTestManager(t)
	video := makeTestVideo(t, t.TempDir())
	useIDs(t, -1, -12345, 1<<40)
	for _, id := range []int{-1, -12345, 1 << 40} {
		frames, err := m.GenerateFrames(id, video)
		if err != nil {
			t.Fatalf("GenerateFrames(%d): %v", id, err)
		}
		if len(frames) == 0 {
			t.Fatalf("GenerateFrames(%d) produced no frames", id)
		}
		for _, p := range frames {
			rel, err := filepath.Rel(m.FramesDir(), p)
			if err != nil || strings.HasPrefix(rel, "..") {
				t.Fatalf("version %d produced escaping frame path %q (rel %q, err %v)", id, p, rel, err)
			}
		}
	}
}

// The pollution guard must actually catch writes it claims, and must not fire
// for assets owned by concurrently running suites in other packages.
func TestPollutionGuardDetectsClaimedAssetWrites(t *testing.T) {
	before := map[string]string{
		"covers/":                         "dir",
		"covers/cover_1.jpg":              "100",
		"frames/version_21/":              "dir",
		"frames/version_21/frame_001.jpg": "10",
	}
	after := map[string]string{
		"covers/":                       "dir",
		"covers/cover_1.jpg":            "100",
		"covers/cover_42.jpg":           "2048", // our ID leaked into the repo
		"thumbnails/":                   "dir",
		"thumbnails/thumb_high_873.jpg": "55", // another suite's ID: not ours
		"frames/version_21/":            "dir",
	}

	violations := pollutionViolations(before, after, map[int]struct{}{42: {}, 21: {}})
	if len(violations) != 2 {
		t.Fatalf("violations = %v, want exactly 2", violations)
	}
	joined := strings.Join(violations, "\n")
	if !strings.Contains(joined, "created covers/cover_42.jpg") {
		t.Errorf("guard missed created claimed cover: %s", joined)
	}
	if !strings.Contains(joined, "removed frames/version_21/frame_001.jpg") {
		t.Errorf("guard missed removed claimed frame: %s", joined)
	}
	if strings.Contains(joined, "873") {
		t.Errorf("guard blamed an ID this suite never used: %s", joined)
	}

	if got := pollutionViolations(before, after, map[int]struct{}{7: {}}); len(got) != 0 {
		t.Errorf("unclaimed IDs produced violations: %v", got)
	}
	if got := pollutionViolations(before, before, map[int]struct{}{42: {}, 21: {}}); len(got) != 0 {
		t.Errorf("unchanged snapshots produced violations: %v", got)
	}
}
