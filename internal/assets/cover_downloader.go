package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CoverDownloader downloads and manages cover artwork.
type CoverDownloader struct {
	assetsRoot    string
	coversDir     string
	thumbnailsDir string
	client        *http.Client
	quality       int
}

// NewCoverDownloader creates a new cover downloader.
func NewCoverDownloader(assetsRoot, coversDir, thumbnailsDir string, quality int) *CoverDownloader {
	return &CoverDownloader{
		assetsRoot:    assetsRoot,
		coversDir:     coversDir,
		thumbnailsDir: thumbnailsDir,
		client:        &http.Client{Timeout: 60 * time.Second},
		quality:       quality,
	}
}

// DownloadCover downloads a cover from URL and saves it with proper naming.
// Returns the local file path.
func (d *CoverDownloader) DownloadCover(ctx context.Context, movieID int, url string) (string, error) {
	if url == "" {
		return "", fmt.Errorf("empty URL")
	}

	// Create covers directory
	coversPath := filepath.Join(d.assetsRoot, d.coversDir)
	if err := os.MkdirAll(coversPath, 0o755); err != nil {
		return "", fmt.Errorf("create covers dir: %w", err)
	}

	// Determine filename from URL or use movie ID
	filename := fmt.Sprintf("cover_%d.jpg", movieID)
	localPath := filepath.Join(coversPath, filename)

	// Check if already exists and valid. Validation (size + JPEG magic bytes)
	// is what decides reuse, so a corrupt leftover is re-downloaded instead of
	// being handed back to the caller.
	if _, statErr := os.Stat(localPath); statErr == nil {
		if verr := d.validateCover(localPath); verr == nil {
			info, _ := os.Stat(localPath)
			slog.Debug("cover already exists", "path", localPath, "size", info.Size())
			return localPath, nil
		} else {
			slog.Warn("existing cover failed validation; re-downloading", "path", localPath, "error", verr)
		}
	}

	// Download with retry
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		var err error
		err = d.downloadFile(ctx, url, localPath)
		if err == nil {
			break
		}
		lastErr = err
		slog.Warn("cover download attempt failed", "attempt", attempt, "url", url, "error", err)
		time.Sleep(time.Duration(attempt) * time.Second)
	}

	if lastErr != nil {
		return "", fmt.Errorf("download failed after 3 attempts: %w", lastErr)
	}

	// Validate downloaded file
	if err := d.validateCover(localPath); err != nil {
		os.Remove(localPath)
		return "", fmt.Errorf("cover validation failed: %w", err)
	}

	slog.Info("cover downloaded", "movieID", movieID, "path", localPath, "url", url)
	return localPath, nil
}

func (d *CoverDownloader) downloadFile(ctx context.Context, url, destPath string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "MovieCatalog/1.0")

	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	// Create temp file first
	tmpPath := destPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}

	_, err = io.Copy(f, resp.Body)
	f.Close()
	if err != nil {
		os.Remove(tmpPath)
		return err
	}

	// Atomic rename
	return os.Rename(tmpPath, destPath)
}

func (d *CoverDownloader) validateCover(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	if info.Size() < 1024 {
		return fmt.Errorf("file too small: %d bytes", info.Size())
	}

	// Check magic bytes for JPEG
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	header := make([]byte, 4)
	if _, err := f.Read(header); err != nil {
		return err
	}

	// JPEG: FF D8 FF
	if !(header[0] == 0xFF && header[1] == 0xD8 && header[2] == 0xFF) {
		return fmt.Errorf("not a valid JPEG")
	}

	return nil
}

// DownloadFromMultipleSources tries multiple sources in order.
func (d *CoverDownloader) DownloadFromMultipleSources(ctx context.Context, movieID int, urls []string) (string, error) {
	for i, url := range urls {
		slog.Debug("trying cover source", "source", i+1, "url", url)
		path, err := d.DownloadCover(ctx, movieID, url)
		if err == nil {
			return path, nil
		}
		slog.Warn("cover source failed", "source", i+1, "url", url, "error", err)
	}
	return "", fmt.Errorf("all cover sources failed")
}

// ComputeSHA256 computes SHA256 hash of a file.
func (d *CoverDownloader) ComputeSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// GetCoverPaths returns all cover-related paths for a movie.
func (d *CoverDownloader) GetCoverPaths(movieID int) (original, low, high string) {
	base := fmt.Sprintf("cover_%d", movieID)
	ext := ".jpg"
	original = filepath.Join(d.assetsRoot, d.coversDir, base+ext)
	low = filepath.Join(d.assetsRoot, d.thumbnailsDir, fmt.Sprintf("thumb_low_%d%s", movieID, ext))
	high = filepath.Join(d.assetsRoot, d.thumbnailsDir, fmt.Sprintf("thumb_high_%d%s", movieID, ext))
	return
}

// CleanupOrphanedCovers removes cover files not referenced in DB.
func (d *CoverDownloader) CleanupOrphanedCovers(validMovieIDs map[int]bool) (int, error) {
	coversPath := filepath.Join(d.assetsRoot, d.coversDir)
	thumbsPath := filepath.Join(d.assetsRoot, d.thumbnailsDir)

	removed := 0
	for _, dir := range []string{coversPath, thumbsPath} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !strings.HasPrefix(name, "cover_") && !strings.HasPrefix(name, "thumb_") {
				continue
			}
			id, ok := movieIDFromAssetName(name)
			if !ok || validMovieIDs[id] {
				continue
			}
			if err := os.Remove(filepath.Join(dir, name)); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// movieIDFromAssetName extracts the movie ID from a generated asset filename
// (cover_12.jpg, thumb_low_12.jpg, thumb_high_12.jpg). Trailing data such as a
// leftover ".tmp" suffix still yields the ID, so interrupted downloads are
// reclaimed by the same sweep.
func movieIDFromAssetName(name string) (int, bool) {
	patterns := []string{"cover_%d.jpg", "thumb_low_%d.jpg", "thumb_high_%d.jpg"}
	for _, pattern := range patterns {
		var id int
		if _, err := fmt.Sscanf(name, pattern, &id); err == nil {
			return id, true
		}
	}
	return 0, false
}
