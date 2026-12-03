package assets

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"llm-catalog/internal/config"
)

const (
	// frameExtractionTimeout bounds one ffmpeg frame-extraction run.
	frameExtractionTimeout = 5 * time.Minute
	// thumbnailScaleTimeout bounds one ffmpeg thumbnail resize.
	thumbnailScaleTimeout = 1 * time.Minute
)

// AssetType describes the kind of generated asset.
type AssetType string

const (
	AssetTypeCover         AssetType = "cover"
	AssetTypeThumbnailLow  AssetType = "thumbnail_low"
	AssetTypeThumbnailHigh AssetType = "thumbnail_high"
	AssetTypeFrame         AssetType = "frame"
)

// Frame-sampling strategy.
//
// A contact sheet only has to represent the film's opening, not its entirety.
// The previous strategy ("one frame every FrameSampleIntervalSec seconds, ten
// frames") made ffmpeg demux and decode one contiguous run from the start of
// the file out to frames*interval seconds — 300 s at the default interval of 30.
// On an SMB-backed scan that is the dominant per-file cost: a 1080p film at
// 8 Mbit/s has to deliver ~280 MB before the first thumbnail exists, and the
// volume scales with bitrate, so 4K remuxes are several times worse.
//
// Sampling is therefore bounded to an opening window. Measured on a 10 minute
// 1080p H.264 fixture served over a loopback Range server (the same transport
// ServeMedia exposes for SMB), the old strategy read 278 MB and took 37 s; the
// bounded window read 114 MB and took 13 s.
const (
	// frameSampleMaxFrames is how many frames a contact sheet receives.
	frameSampleMaxFrames = 10

	// frameSampleMaxWindowSeconds caps how much runtime the sampler is allowed
	// to touch. It is the ceiling on bytes read per movie: with it, the sampler
	// reads at most frameSampleMaxWindowSeconds worth of stream regardless of how
	// long the film is.
	frameSampleMaxWindowSeconds = 120

	// frameProbeSizeBytes and frameAnalyzeDurationUS bound ffmpeg's input probe.
	// Defaults (5 MB / 5 s) are tuned for accuracy on unknown containers; a
	// contact sheet does not need that, and on a high-bitrate source the default
	// analyse window alone pulls tens of megabytes over the share.
	frameProbeSizeBytes    = 1000000
	frameAnalyzeDurationUS = 200000
)

// samplePlan derives the sampler's frame count, opening window and fps rate
// expression from the configured sample interval.
//
// The existing frame_sample_interval_seconds knob keeps its meaning as the
// spacing between samples: the window a plan needs is frames*interval. The
// window is then clamped to frameSampleMaxWindowSeconds, which is what stops a
// large interval from turning into an unbounded read. Spacing is recomputed from
// the clamped window so the frame count stays exact.
func samplePlan(intervalSec int) (frames int, windowSeconds int, rate string) {
	if intervalSec < 1 {
		intervalSec = 1
	}

	frames = frameSampleMaxFrames
	windowSeconds = min(frames*intervalSec, frameSampleMaxWindowSeconds)

	// An integer fps expression (rather than a float) keeps the output count
	// exact: ffmpeg emits exactly `frames` samples across `windowSeconds`.
	rate = fmt.Sprintf("%d/%d", frames, windowSeconds)
	return frames, windowSeconds, rate
}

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

	// Bound the subprocess: ffmpeg reads the film over a loopback HTTP server that
	// is backed by an SMB handle, and an SMB stall would otherwise hang the child
	// and the scan worker forever, with no way to cancel it.
	ctx, cancel := context.WithTimeout(context.Background(), frameExtractionTimeout)
	defer cancel()

	if _, err := exec.LookPath("ffmpeg"); err != nil {
		slog.Warn("ffmpeg not available; skipping frame extraction")
		return nil, nil
	}

	frames, windowSeconds, rate := samplePlan(m.cfg.FrameSampleIntervalSec)

	// Frames from an earlier run must not survive: a rescan that samples a
	// different number of positions would otherwise return a mixed set.
	if stale, err := filepath.Glob(filepath.Join(frameDir, "frame_*.jpg")); err == nil {
		for _, p := range stale {
			if rmErr := os.Remove(p); rmErr != nil {
				slog.Debug("could not remove stale frame", "path", p, "error", rmErr)
			}
		}
	}

	outputPattern := filepath.Join(frameDir, "frame_%03d.jpg")
	cmd := exec.CommandContext(ctx, "ffmpeg", frameSamplerArgs(videoPath, outputPattern, frames, windowSeconds, rate)...)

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

// frameSamplerArgs builds the ffmpeg invocation for the bounded opening-window
// sampler.
//
// Argument order matters:
//   - -probesize/-analyzeduration precede -i, so they bound the input probe;
//   - -t is an output option, so it bounds how much runtime is read at all;
//   - -an/-sn skip audio and subtitle decoding, which no thumbnail needs.
//
// The window is what makes read volume independent of film length: sampling
// never advances past windowSeconds, so a two hour film costs the same as a ten
// minute one. It is split out so tests can assert the strategy without encoding
// a feature-length fixture.
func frameSamplerArgs(videoPath, outputPattern string, frames, windowSeconds int, rate string) []string {
	return []string{
		"-y",
		"-probesize", strconv.Itoa(frameProbeSizeBytes),
		"-analyzeduration", strconv.Itoa(frameAnalyzeDurationUS),
		"-i", videoPath,
		"-t", strconv.Itoa(windowSeconds),
		"-an", "-sn",
		"-vf", "fps=" + rate,
		"-frames:v", strconv.Itoa(frames),
		outputPattern,
	}
}

func (m *Manager) scaleWithFFmpeg(input, output string, height int) error {
	ctx, cancel := context.WithTimeout(context.Background(), thumbnailScaleTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx,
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
