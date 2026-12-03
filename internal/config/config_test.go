package config

import (
	"testing"
)

func TestConfig_Load(t *testing.T) {
	// Test loading a valid config
	cfg, err := Load("../../config.yaml.example")
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	if len(cfg.Endpoints) != 2 {
		t.Errorf("expected 2 endpoints, got %d", len(cfg.Endpoints))
	}

	if cfg.Endpoints[0].ID != "synology-home" {
		t.Errorf("expected endpoint id 'synology-home', got %q", cfg.Endpoints[0].ID)
	}
	if cfg.Endpoints[0].Root != "smb://synology4.local/data18/Филмови" {
		t.Errorf("expected root 'smb://synology4.local/data18/Филмови', got %q", cfg.Endpoints[0].Root)
	}

	if cfg.Database.Path != "./data/movie_catalog.sqlite" {
		t.Errorf("expected database path './data/movie_catalog.sqlite', got %q", cfg.Database.Path)
	}

	if cfg.Scanner.WorkerCount != 8 {
		t.Errorf("expected worker_count 8, got %d", cfg.Scanner.WorkerCount)
	}

	if cfg.Scanner.FastScan != true {
		t.Errorf("expected fast_scan true, got %v", cfg.Scanner.FastScan)
	}

	if cfg.Assets.CoverSize != "original" {
		t.Errorf("expected cover_size 'original', got %q", cfg.Assets.CoverSize)
	}

	if cfg.TMDB.APIKey == "" {
		t.Error("expected TMDB API key to be set")
	}

	if cfg.TMDB.APIReadAccessToken == "" {
		t.Error("expected TMDB API read access token to be set")
	}
}

func TestConfig_Load_MissingFile(t *testing.T) {
	_, err := Load("nonexistent.yaml")
	if err == nil {
		t.Fatal("expected error for non-existent config file")
	}
}

func TestConfig_Validate_EmptyEndpoints(t *testing.T) {
	cfg := &Config{}
	err := cfg.validate()
	if err == nil {
		t.Fatal("expected error for empty endpoints")
	}
}

func TestConfig_Validate_EmptyDatabasePath(t *testing.T) {
	cfg := &Config{
		Endpoints: []Endpoint{
			{ID: "test", Name: "Test", Root: "smb://test/share"},
		},
	}
	err := cfg.validate()
	if err == nil {
		t.Fatal("expected error for empty database path")
	}
}
