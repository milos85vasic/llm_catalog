package scanner

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"llm-catalog/internal/config"
)

// Scanner walks endpoints recursively, detects movies, and populates the DB.
type Scanner struct {
	cfg      *config.Config
	database *sql.DB
	mu       sync.Mutex
}

// New creates a Scanner.
func New(cfg *config.Config, database *sql.DB) *Scanner {
	return &Scanner{cfg: cfg, database: database}
}

// Scan walks all configured endpoints.
func (s *Scanner) Scan(rescanOnly bool) error {
	slog.Info("starting scan", "rescan_only", rescanOnly, "endpoints", len(s.cfg.Endpoints))

	var wg sync.WaitGroup
	errCh := make(chan error, len(s.cfg.Endpoints))

	for _, ep := range s.cfg.Endpoints {
		wg.Add(1)
		go func(endpoint config.Endpoint) {
			defer wg.Done()
			if err := s.scanEndpoint(context.Background(), endpoint, rescanOnly); err != nil {
				errCh <- fmt.Errorf("endpoint %s: %w", endpoint.ID, err)
			}
		}(ep)
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		slog.Error("scan error", "error", err)
	}

	slog.Info("scan complete")
	return nil
}

func (s *Scanner) scanEndpoint(ctx context.Context, ep config.Endpoint, rescanOnly bool) error {
	slog.Info("scanning endpoint", "id", ep.ID, "root", ep.Root)

	if !strings.HasPrefix(ep.Root, "smb://") {
		return fmt.Errorf("unsupported endpoint type %q: only smb:// roots supported in Phase 1", ep.Type)
	}

	// Walk the SMB root recursively.
	return s.walkDirectory(ctx, ep, ep.Root, rescanOnly)
}

func (s *Scanner) walkDirectory(ctx context.Context, ep config.Endpoint, dirPath string, rescanOnly bool) error {
	slog.Debug("walking directory", "path", dirPath)

	entries, err := listSMBDirectory(ep, dirPath)
	if err != nil {
		slog.Warn("failed to list directory", "path", dirPath, "error", err)
		return err
	}

	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		fullPath := filepath.Join(dirPath, entry.Name)

		if entry.IsDir {
			// Recurse into subdirectory
			if err := s.walkDirectory(ctx, ep, fullPath, rescanOnly); err != nil {
				return err
			}
			continue
		}

		// Process video files
		if isVideoFile(entry.Name, s.cfg.Scanner.VideoExtensions) {
			if err := s.processVideoFile(ep, fullPath, rescanOnly); err != nil {
				slog.Warn("failed to process video file", "path", fullPath, "error", err)
			}
		}
	}

	return nil
}

func (s *Scanner) processVideoFile(_ config.Endpoint, filePath string, _ bool) error {
	slog.Debug("processing video file", "path", filePath)

	// TODO: fingerprint + change detection
	// TODO: metadata enrichment via TMDB/OMDB
	// TODO: thumbnail generation
	// TODO: LLM for ambiguous content
	// TODO: DB insert

	return nil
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

// listSMBDirectory lists entries in an SMB directory. Stub for Phase 1.
func listSMBDirectory(_ config.Endpoint, _ string) ([]SMBEntry, error) {
	// SMB listing not yet implemented — return empty for now.
	return nil, nil
}

// SMBEntry represents a directory entry.
type SMBEntry struct {
	Name    string
	IsDir   bool
	Size    int64
	ModTime int64
}
