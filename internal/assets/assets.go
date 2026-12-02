package assets

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"llm-catalog/internal/config"
)

// AssetType describes the kind of generated asset.
type AssetType string

const (
	AssetTypeCover         AssetType = "cover"
	AssetTypeThumbnailLow  AssetType = "thumbnail_low"
	AssetTypeThumbnailHigh AssetType = "thumbnail_high"
	AssetTypeFrame         AssetType = "frame"
)

// Manager handles generation and storage of movie assets.
type Manager struct {
	cfg  config.Assets
	http *http.Client
}

// NewManager creates an assets manager.
func NewManager(cfg config.Assets) *Manager {
	return &Manager{
		cfg:  cfg,
		http: &http.Client{Timeout: 30 * time.Second},
	}
}

// CoversDir returns the absolute covers directory.
func (m *Manager) CoversDir() string {
	return filepath.Join(m.cfg.Root, m.cfg.CoversDir)
}

// ThumbnailsDir returns the absolute thumbnails directory.
func (m *Manager) ThumbnailsDir() string {
	return filepath.Join(m.cfg.Root, m.cfg.ThumbnailsDir)
}

// FramesDir returns the absolute frames directory.
func (m *Manager) FramesDir() string {
	return filepath.Join(m.cfg.Root, m.cfg.FramesDir)
}

// EnsureDirs creates all asset subdirectories.
func (m *Manager) EnsureDirs() error {
	for _, dir := range []string{m.CoversDir(), m.ThumbnailsDir(), m.FramesDir()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create asset dir %s: %w", dir, err)
		}
	}
	slog.Info("asset directories ready", "root", m.cfg.Root)
	return nil
}

// DownloadCover downloads a poster from a URL and stores it under assets/covers.
func (m *Manager) DownloadCover(versionID int, posterURL string) (string, error) {
	if posterURL == "" {
		return "", nil
	}

	resp, err := m.http.Get(posterURL)
	if err != nil {
		return "", fmt.Errorf("download cover: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cover download status %d", resp.StatusCode)
	}

	filename := fmt.Sprintf("cover_%d.jpg", versionID)
	outPath := filepath.Join(m.CoversDir(), filename)

	if err := writeFile(outPath, resp.Body); err != nil {
		return "", fmt.Errorf("write cover: %w", err)
	}

	slog.Debug("cover downloaded", "version", versionID, "path", outPath)
	return outPath, nil
}

// GenerateThumbnails creates low and high quality thumbnails from a cover image.
func (m *Manager) GenerateThumbnails(versionID int, coverPath string) (lowPath, highPath string, err error) {
	if coverPath == "" {
		return "", "", nil
	}

	lowPath = filepath.Join(m.ThumbnailsDir(), fmt.Sprintf("thumb_low_%d.jpg", versionID))
	highPath = filepath.Join(m.ThumbnailsDir(), fmt.Sprintf("thumb_high_%d.jpg", versionID))

	// Prefer ffmpeg if available for quality scaling
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		if err := m.scaleWithFFmpeg(coverPath, lowPath, m.cfg.ThumbnailLowHeight); err != nil {
			slog.Warn("ffmpeg low thumbnail failed, falling back", "error", err)
		}
		if err := m.scaleWithFFmpeg(coverPath, highPath, m.cfg.ThumbnailHighHeight); err != nil {
			slog.Warn("ffmpeg high thumbnail failed, falling back", "error", err)
		}
	} else {
		// Fallback: copy cover as both thumbnails
		if err := copyFile(coverPath, lowPath); err != nil {
			return "", "", err
		}
		if err := copyFile(coverPath, highPath); err != nil {
			return "", "", err
		}
	}

	return lowPath, highPath, nil
}

// GenerateFrames extracts representative frames from a video file using ffmpeg.
func (m *Manager) GenerateFrames(versionID int, videoPath string) ([]string, error) {
	if !m.cfg.GenerateVideoThumbnails {
		return nil, nil
	}

	frameDir := filepath.Join(m.FramesDir(), fmt.Sprintf("version_%d", versionID))
	if err := os.MkdirAll(frameDir, 0o755); err != nil {
		return nil, fmt.Errorf("create frames dir: %w", err)
	}

	if _, err := exec.LookPath("ffmpeg"); err != nil {
		slog.Warn("ffmpeg not available; skipping frame extraction")
		return nil, nil
	}

	outputPattern := filepath.Join(frameDir, "frame_%03d.jpg")
	cmd := exec.Command(
		"ffmpeg", "-y",
		"-i", videoPath,
		"-vf", fmt.Sprintf("fps=1/%d", m.cfg.FrameSampleIntervalSec),
		"-frames:v", "10",
		outputPattern,
	)

	if out, err := cmd.CombinedOutput(); err != nil {
		slog.Warn("ffmpeg frame extraction failed", "video", videoPath, "output", string(out))
		return nil, nil // non-fatal
	}

	// Collect generated frames
	matches, err := filepath.Glob(filepath.Join(frameDir, "frame_*.jpg"))
	if err != nil {
		return nil, err
	}
	return matches, nil
}

func (m *Manager) scaleWithFFmpeg(input, output string, height int) error {
	cmd := exec.Command(
		"ffmpeg", "-y",
		"-i", input,
		"-vf", fmt.Sprintf("scale=-2:%d", height),
		"-q:v", fmt.Sprintf("%d", m.cfg.ThumbnailQuality),
		output,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg scale: %w (output: %s)", err, string(out))
	}
	return nil
}

func writeFile(path string, r io.Reader) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, r)
	return err
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}
