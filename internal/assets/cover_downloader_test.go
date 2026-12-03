package assets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// repoAssetsDir is the real ./assets directory of the checkout. Tests must
// never write there; TestMain in assets_test.go asserts it is unchanged.
func repoAssetsDir() string {
	return filepath.Clean(filepath.Join("..", "..", "assets"))
}

// newTestDownloader returns a CoverDownloader rooted in a t.TempDir().
func newTestDownloader(t *testing.T) *CoverDownloader {
	t.Helper()
	root := t.TempDir()
	if abs, err := filepath.Abs(root); err == nil {
		if repoAbs, rerr := filepath.Abs(repoAssetsDir()); rerr == nil {
			if rel, rerr := filepath.Rel(repoAbs, abs); rerr == nil && !strings.HasPrefix(rel, "..") {
				t.Fatalf("temp assets root %q is inside the repository assets dir %q", abs, repoAbs)
			}
		}
	}
	return NewCoverDownloader(root, "covers", "thumbnails", 3)
}

// noiseJPEG encodes a genuine JPEG of the given dimensions. The pixel content is
// deterministic pseudo-noise so the compressed payload is realistically large.
func noiseJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(0x9E3779B9)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			seed = seed*1664525 + 1013904223
			v := uint8(seed >> 24)
			img.Set(x, y, color.RGBA{R: v, G: v >> 1, B: v >> 2, A: 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

// tinyJPEG encodes a real but very small (well under 1024 bytes) JPEG.
func tinyJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 10}); err != nil {
		t.Fatalf("encode tiny jpeg: %v", err)
	}
	return buf.Bytes()
}

func noisePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(0x1234567)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			seed = seed*1664525 + 1013904223
			v := uint8(seed >> 24)
			img.Set(x, y, color.RGBA{R: v, G: 255 - v, B: v / 2, A: 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func isJPEG(t *testing.T, data []byte) bool {
	t.Helper()
	return len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF
}

// serveBytes returns a test server that always answers 200 with body and counts hits.
func serveBytes(t *testing.T, body []byte) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// serveStatus returns a test server that always answers with the given HTTP status.
func serveStatus(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCoverDownloaderSuccess(t *testing.T) {
	useIDs(t, 42)
	d := newTestDownloader(t)
	body := noiseJPEG(t, 800, 1200)
	if len(body) <= 10*1024 {
		t.Fatalf("test image too small to be meaningful: %d bytes", len(body))
	}
	srv, hits := serveBytes(t, body)

	path, err := d.DownloadCover(context.Background(), 42, srv.URL)
	if err != nil {
		t.Fatalf("DownloadCover: %v", err)
	}

	want := filepath.Join(d.assetsRoot, "covers", "cover_42.jpg")
	if path != want {
		t.Errorf("path = %q, want %q", path, want)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read downloaded cover: %v", err)
	}
	if len(got) != len(body) {
		t.Errorf("downloaded %d bytes, want %d", len(got), len(body))
	}
	if !isJPEG(t, got) {
		t.Errorf("downloaded file is not a JPEG (first bytes %x)", got[:min(4, len(got))])
	}
	if n := atomic.LoadInt32(hits); n != 1 {
		t.Errorf("source hits = %d, want 1", n)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temporary download file was left behind: %v", err)
	}
}

func TestCoverDownloaderEmptyURL(t *testing.T) {
	useIDs(t, 1)
	d := newTestDownloader(t)
	path, err := d.DownloadCover(context.Background(), 1, "")
	if err == nil {
		t.Fatalf("expected error for empty URL, got nil (path %q)", path)
	}
	if !strings.Contains(err.Error(), "empty URL") {
		t.Errorf("error = %v, want mention of empty URL", err)
	}
}

func TestCoverDownloaderRejectsInvalidPayloads(t *testing.T) {
	useIDs(t, 7)
	pngBytes := noisePNG(t, 800, 1200)
	if len(pngBytes) < 10*1024 {
		t.Fatalf("png fixture too small: %d bytes", len(pngBytes))
	}
	htmlBytes := bytes.Repeat([]byte("<html>not an image at all</html>\n"), 400) // ~11KB
	junkBytes := bytes.Repeat([]byte{0x42}, 5000)                                // 5KB of non-image

	tests := []struct {
		name    string
		payload []byte
		wantErr string
	}{
		{name: "too small jpeg", payload: tinyJPEG(t), wantErr: "too small"},
		{name: "non image bytes", payload: junkBytes, wantErr: "not a valid JPEG"},
		{name: "html error page", payload: htmlBytes, wantErr: "not a valid JPEG"},
		{name: "png image", payload: pngBytes, wantErr: "not a valid JPEG"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDownloader(t)
			srv, _ := serveBytes(t, tc.payload)

			path, err := d.DownloadCover(context.Background(), 7, srv.URL)
			if err == nil {
				t.Fatalf("expected rejection, download succeeded: %q", path)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to contain %q", err, tc.wantErr)
			}

			// A rejected cover must not survive on disk.
			addr := filepath.Join(d.assetsRoot, "covers", "cover_7.jpg")
			if _, statErr := os.Stat(addr); !os.IsNotExist(statErr) {
				t.Errorf("rejected cover still present at %s (stat err %v)", addr, statErr)
			}
			if _, statErr := os.Stat(addr + ".tmp"); !os.IsNotExist(statErr) {
				t.Errorf("temp file left behind after rejection: %v", statErr)
			}
		})
	}
}

// HTTP failures are retried three times with increasing sleeps, so these
// subtests are parallel to keep wall-clock cost down.
func TestCoverDownloaderHTTPFailures(t *testing.T) {
	useIDs(t, 11)
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			d := newTestDownloader(t)
			srv := serveStatus(t, status)

			path, err := d.DownloadCover(context.Background(), 11, srv.URL)
			if err == nil {
				t.Fatalf("expected error for HTTP %d, got path %q", status, path)
			}
			if !strings.Contains(err.Error(), "download failed after 3 attempts") {
				t.Errorf("error = %v, want retry exhaustion message", err)
			}
			if !strings.Contains(err.Error(), "HTTP "+strconv.Itoa(status)) {
				t.Errorf("error = %v, want it to mention HTTP %d", err, status)
			}

			addr := filepath.Join(d.assetsRoot, "covers", "cover_11.jpg")
			if _, statErr := os.Stat(addr); !os.IsNotExist(statErr) {
				t.Errorf("file written despite HTTP %d: %v", status, statErr)
			}
		})
	}
}

func TestDownloadFromMultipleSourcesFallback(t *testing.T) {
	useIDs(t, 99)
	t.Parallel()
	d := newTestDownloader(t)
	bad := serveStatus(t, http.StatusInternalServerError)
	body := noiseJPEG(t, 600, 900)
	good, hits := serveBytes(t, body)

	path, err := d.DownloadFromMultipleSources(context.Background(), 99, []string{bad.URL, good.URL})
	if err != nil {
		t.Fatalf("DownloadFromMultipleSources: %v", err)
	}
	want := filepath.Join(d.assetsRoot, "covers", "cover_99.jpg")
	if path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read cover: %v", err)
	}
	if !isJPEG(t, data) {
		t.Errorf("fallback cover is not a JPEG")
	}
	if n := atomic.LoadInt32(hits); n != 1 {
		t.Errorf("good source hits = %d, want 1", n)
	}
}

func TestDownloadFromMultipleSourcesAllFail(t *testing.T) {
	useIDs(t, 5)
	t.Parallel()
	d := newTestDownloader(t)
	a := serveStatus(t, http.StatusNotFound)
	b := serveStatus(t, http.StatusInternalServerError)

	path, err := d.DownloadFromMultipleSources(context.Background(), 5, []string{a.URL, b.URL})
	if err == nil {
		t.Fatalf("expected error when all sources fail, got path %q", path)
	}
	if !strings.Contains(err.Error(), "all cover sources failed") {
		t.Errorf("error = %v, want 'all cover sources failed'", err)
	}
	entries, rerr := os.ReadDir(filepath.Join(d.assetsRoot, "covers"))
	if rerr != nil && !os.IsNotExist(rerr) {
		t.Fatalf("read covers dir: %v", rerr)
	}
	if len(entries) != 0 {
		t.Errorf("covers dir contains %d entries after total failure, want 0", len(entries))
	}
}

func TestDownloadFromMultipleSourcesEmptyList(t *testing.T) {
	useIDs(t, 1)
	d := newTestDownloader(t)
	if _, err := d.DownloadFromMultipleSources(context.Background(), 1, nil); err == nil {
		t.Fatal("expected error for empty source list")
	}
}

// Deduplication is keyed on the movie ID / destination path: a second download
// for the same movie must reuse the existing file instead of writing another.
func TestDownloadCoverDeduplicatesSameMovie(t *testing.T) {
	useIDs(t, 3)
	d := newTestDownloader(t)
	body := noiseJPEG(t, 700, 1000)
	srv, hits := serveBytes(t, body)

	first, err := d.DownloadCover(context.Background(), 3, srv.URL)
	if err != nil {
		t.Fatalf("first download: %v", err)
	}
	firstInfo, err := os.Stat(first)
	if err != nil {
		t.Fatalf("stat first: %v", err)
	}
	firstHash, err := d.ComputeSHA256(first)
	if err != nil {
		t.Fatalf("hash first: %v", err)
	}

	second, err := d.DownloadCover(context.Background(), 3, srv.URL)
	if err != nil {
		t.Fatalf("second download: %v", err)
	}
	if second != first {
		t.Errorf("second path = %q, want %q", second, first)
	}
	if n := atomic.LoadInt32(hits); n != 1 {
		t.Errorf("source hits = %d, want 1 (second call must short-circuit on the existing file)", n)
	}

	entries, err := os.ReadDir(filepath.Join(d.assetsRoot, "covers"))
	if err != nil {
		t.Fatalf("read covers dir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("covers dir has %d entries, want 1 (no duplicate file)", len(entries))
	}
	secondInfo, err := os.Stat(second)
	if err != nil {
		t.Fatalf("stat second: %v", err)
	}
	if secondInfo.Size() != firstInfo.Size() {
		t.Errorf("size changed on dedup: %d -> %d", firstInfo.Size(), secondInfo.Size())
	}
	secondHash, err := d.ComputeSHA256(second)
	if err != nil {
		t.Fatalf("hash second: %v", err)
	}
	if secondHash != firstHash {
		t.Errorf("content changed on dedup: %s -> %s", firstHash, secondHash)
	}
}

// Identical bytes for two different movies produce two files: dedup is by movie
// ID, not by content hash. Asserted as the real contract so a future change to
// content-addressed storage shows up as a deliberate test update.
func TestIdenticalBytesForDifferentMoviesAreNotContentDeduped(t *testing.T) {
	useIDs(t, 1, 2)
	d := newTestDownloader(t)
	body := noiseJPEG(t, 500, 750)
	srv, _ := serveBytes(t, body)

	p1, err := d.DownloadCover(context.Background(), 1, srv.URL)
	if err != nil {
		t.Fatalf("download 1: %v", err)
	}
	p2, err := d.DownloadCover(context.Background(), 2, srv.URL)
	if err != nil {
		t.Fatalf("download 2: %v", err)
	}
	if p1 == p2 {
		t.Fatalf("different movies share one path: %q", p1)
	}
	h1, err := d.ComputeSHA256(p1)
	if err != nil {
		t.Fatalf("hash 1: %v", err)
	}
	h2, err := d.ComputeSHA256(p2)
	if err != nil {
		t.Fatalf("hash 2: %v", err)
	}
	if h1 != h2 {
		t.Errorf("identical source bytes produced different hashes: %s vs %s", h1, h2)
	}
	entries, err := os.ReadDir(filepath.Join(d.assetsRoot, "covers"))
	if err != nil {
		t.Fatalf("read covers dir: %v", err)
	}
	if len(entries) != 2 {
		t.Errorf("covers dir has %d entries, want 2", len(entries))
	}
}

// A pre-existing file that is large enough but is not a JPEG must be replaced,
// not trusted (regression for the exists-check trusting size alone).
func TestDownloadCoverReplacesCorruptExistingFile(t *testing.T) {
	useIDs(t, 9)
	d := newTestDownloader(t)
	coversDir := filepath.Join(d.assetsRoot, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatalf("mkdir covers: %v", err)
	}
	existing := filepath.Join(coversDir, "cover_9.jpg")
	if err := os.WriteFile(existing, bytes.Repeat([]byte("X"), 5000), 0o644); err != nil {
		t.Fatalf("seed corrupt cover: %v", err)
	}

	body := noiseJPEG(t, 640, 960)
	srv, hits := serveBytes(t, body)

	path, err := d.DownloadCover(context.Background(), 9, srv.URL)
	if err != nil {
		t.Fatalf("DownloadCover: %v", err)
	}
	if n := atomic.LoadInt32(hits); n != 1 {
		t.Errorf("source hits = %d, want 1 (corrupt existing file must be re-downloaded)", n)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read cover: %v", err)
	}
	if !isJPEG(t, data) {
		t.Errorf("corrupt file was not replaced; first bytes %x", data[:min(4, len(data))])
	}
}

// A valid 1024-byte existing cover is accepted by validateCover, so it must also
// short-circuit the download (off-by-one guard on the cache check).
func TestDownloadCoverReusesExistingValidFileAtSizeBoundary(t *testing.T) {
	useIDs(t, 4)
	d := newTestDownloader(t)
	coversDir := filepath.Join(d.assetsRoot, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatalf("mkdir covers: %v", err)
	}
	padded := make([]byte, 1024)
	copy(padded, tinyJPEG(t))
	existing := filepath.Join(coversDir, "cover_4.jpg")
	if err := os.WriteFile(existing, padded, 0o644); err != nil {
		t.Fatalf("seed cover: %v", err)
	}

	srv, hits := serveBytes(t, noiseJPEG(t, 400, 600))
	path, err := d.DownloadCover(context.Background(), 4, srv.URL)
	if err != nil {
		t.Fatalf("DownloadCover: %v", err)
	}
	if path != existing {
		t.Errorf("path = %q, want %q", path, existing)
	}
	if n := atomic.LoadInt32(hits); n != 0 {
		t.Errorf("source hits = %d, want 0 (valid existing cover must be reused)", n)
	}
}

func TestValidateCoverBoundaries(t *testing.T) {
	d := newTestDownloader(t)
	dir := t.TempDir()

	write := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	jpegMagic := []byte{0xFF, 0xD8, 0xFF, 0xE0}

	t.Run("1023 bytes rejected", func(t *testing.T) {
		data := make([]byte, 1023)
		copy(data, jpegMagic)
		if err := d.validateCover(write("small.jpg", data)); err == nil {
			t.Fatal("expected size rejection for 1023-byte file")
		} else if !strings.Contains(err.Error(), "too small") {
			t.Errorf("error = %v, want 'too small'", err)
		}
	})

	t.Run("1024 bytes accepted", func(t *testing.T) {
		data := make([]byte, 1024)
		copy(data, jpegMagic)
		if err := d.validateCover(write("exact.jpg", data)); err != nil {
			t.Fatalf("expected 1024-byte file to pass, got %v", err)
		}
	})

	t.Run("gif magic rejected", func(t *testing.T) {
		data := make([]byte, 2048)
		copy(data, []byte("GIF89a"))
		if err := d.validateCover(write("anim.gif", data)); err == nil {
			t.Fatal("expected non-JPEG rejection")
		}
	})

	t.Run("missing file", func(t *testing.T) {
		if err := d.validateCover(filepath.Join(dir, "nope.jpg")); err == nil {
			t.Fatal("expected error for missing file")
		}
	})

	// Documented gap: validateCover inspects magic bytes and size only. A real
	// 1x1 PNG padded past the size floor is rejected, but a JPEG with absurd
	// dimensions is accepted because dimensions are never decoded.
	t.Run("dimensions are not validated", func(t *testing.T) {
		data := noiseJPEG(t, 3, 3)
		if len(data) < 1024 {
			data = append(data, make([]byte, 1024-len(data))...)
		}
		if err := d.validateCover(write("tiny-dims.jpg", data)); err != nil {
			t.Fatalf("3x3 JPEG was rejected on dimensions (%v); update this test if dimension checks are added", err)
		}
	})
}

func TestComputeSHA256(t *testing.T) {
	d := newTestDownloader(t)
	p := filepath.Join(t.TempDir(), "abc.bin")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := d.ComputeSHA256(p)
	if err != nil {
		t.Fatalf("ComputeSHA256: %v", err)
	}
	// SHA-256("abc")
	want := "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got != want {
		t.Errorf("hash = %s, want %s", got, want)
	}
	if _, err := d.ComputeSHA256(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("expected error for missing file")
	}
}

func TestGetCoverPaths(t *testing.T) {
	useIDs(t, 12)
	d := newTestDownloader(t)
	orig, low, high := d.GetCoverPaths(12)
	wantOrig := filepath.Join(d.assetsRoot, "covers", "cover_12.jpg")
	wantLow := filepath.Join(d.assetsRoot, "thumbnails", "thumb_low_12.jpg")
	wantHigh := filepath.Join(d.assetsRoot, "thumbnails", "thumb_high_12.jpg")
	if orig != wantOrig || low != wantLow || high != wantHigh {
		t.Errorf("GetCoverPaths(12) = (%q,%q,%q), want (%q,%q,%q)", orig, low, high, wantOrig, wantLow, wantHigh)
	}
	for _, p := range []string{orig, low, high} {
		rel, err := filepath.Rel(d.assetsRoot, p)
		if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			t.Errorf("path %q escapes assets root %q (rel %q, err %v)", p, d.assetsRoot, rel, err)
		}
	}
}

// CleanupOrphanedCovers must remove both orphaned covers and orphaned
// thumbnails, keep referenced files, and leave unrelated files alone.
func TestCleanupOrphanedCovers(t *testing.T) {
	useIDs(t, 1, 2, 3, 22)
	d := newTestDownloader(t)
	coversDir := filepath.Join(d.assetsRoot, "covers")
	thumbsDir := filepath.Join(d.assetsRoot, "thumbnails")
	framesDir := filepath.Join(d.assetsRoot, "frames")
	for _, dir := range []string{coversDir, thumbsDir, framesDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	seed := func(dir, name string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
		return p
	}

	keepCover := seed(coversDir, "cover_1.jpg")
	orphanCover := seed(coversDir, "cover_2.jpg")
	orphanCover3 := seed(coversDir, "cover_3.jpg")
	unrelated := seed(coversDir, "readme.txt")
	keepLow := seed(thumbsDir, "thumb_low_1.jpg")
	keepHigh := seed(thumbsDir, "thumb_high_1.jpg")
	orphanLow := seed(thumbsDir, "thumb_low_2.jpg")
	orphanHigh := seed(thumbsDir, "thumb_high_2.jpg")
	frameFile := seed(framesDir, "frame_001.jpg")
	if err := os.MkdirAll(filepath.Join(coversDir, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	nestedFile := seed(filepath.Join(coversDir, "nested"), "cover_2.jpg")

	removed, err := d.CleanupOrphanedCovers(map[int]bool{1: true})
	if err != nil {
		t.Fatalf("CleanupOrphanedCovers: %v", err)
	}
	if want := 4; removed != want {
		t.Errorf("removed = %d, want %d", removed, want)
	}

	for _, p := range []string{keepCover, unrelated, keepLow, keepHigh, frameFile, nestedFile} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("referenced/unrelated file was removed: %s (%v)", p, err)
		}
	}
	for _, p := range []string{orphanCover, orphanCover3, orphanLow, orphanHigh} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("orphaned file was not removed: %s (stat err %v)", p, err)
		}
	}
}

func TestCleanupOrphanedCoversMissingDirs(t *testing.T) {
	d := newTestDownloader(t)
	removed, err := d.CleanupOrphanedCovers(nil)
	if err != nil {
		t.Fatalf("CleanupOrphanedCovers on empty root: %v", err)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
}

func TestCleanupOrphanedCoversKeepsEverythingWhenAllReferenced(t *testing.T) {
	useIDs(t, 1, 22)
	d := newTestDownloader(t)
	coversDir := filepath.Join(d.assetsRoot, "covers")
	thumbsDir := filepath.Join(d.assetsRoot, "thumbnails")
	for _, dir := range []string{coversDir, thumbsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	for _, name := range []string{"cover_1.jpg", "cover_22.jpg"} {
		if err := os.WriteFile(filepath.Join(coversDir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	for _, name := range []string{"thumb_low_22.jpg", "thumb_high_22.jpg"} {
		if err := os.WriteFile(filepath.Join(thumbsDir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	removed, err := d.CleanupOrphanedCovers(map[int]bool{1: true, 22: true})
	if err != nil {
		t.Fatalf("CleanupOrphanedCovers: %v", err)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
}

// Cover filenames are derived from integer IDs, so no input can escape the
// assets root: assert containment for hostile-looking IDs.
func TestCoverDownloaderPathsCannotEscapeRoot(t *testing.T) {
	d := newTestDownloader(t)
	ids := []int{0, -1, -999999, 1 << 40, 1<<62 - 1}
	useIDs(t, ids...)
	for _, id := range ids {
		orig, low, high := d.GetCoverPaths(id)
		for _, p := range []string{orig, low, high} {
			rel, err := filepath.Rel(d.assetsRoot, p)
			if err != nil {
				t.Fatalf("Rel(%q, %q): %v", d.assetsRoot, p, err)
			}
			if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
				t.Errorf("id %d produced escaping path %q (rel %q)", id, p, rel)
			}
			if strings.Contains(rel, "..") {
				t.Errorf("id %d produced path with traversal element: %q", id, rel)
			}
		}
	}

	// A server URL that embeds traversal characters must not influence the
	// destination filename either.
	body := noiseJPEG(t, 300, 450)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	path, err := d.DownloadCover(context.Background(), 1, srv.URL+"/../../../../tmp/evil.jpg")
	if err != nil {
		t.Fatalf("DownloadCover: %v", err)
	}
	rel, err := filepath.Rel(d.assetsRoot, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("download wrote outside assets root: %q (rel %q, err %v)", path, rel, err)
	}
}

// Guard: the SHA-256 helper and the downloader agree on the stored bytes.
func TestComputeSHA256MatchesServedBytes(t *testing.T) {
	useIDs(t, 8)
	d := newTestDownloader(t)
	body := noiseJPEG(t, 320, 480)
	srv, _ := serveBytes(t, body)
	path, err := d.DownloadCover(context.Background(), 8, srv.URL)
	if err != nil {
		t.Fatalf("DownloadCover: %v", err)
	}
	got, err := d.ComputeSHA256(path)
	if err != nil {
		t.Fatalf("ComputeSHA256: %v", err)
	}
	h := sha256Hex(body)
	if got != h {
		t.Errorf("hash = %s, want %s", got, h)
	}
}
