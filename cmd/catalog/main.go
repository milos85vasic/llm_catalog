package main

import (
	"fmt"
	"os"
	"strings"

	"llm-catalog/internal/assets"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/metadata"
	"llm-catalog/internal/scanner"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]

	// A trailing --help/-h must never trigger real work: `catalog scan --help`
	// used to start a full catalogue scan, which is a dangerous surprise.
	for _, arg := range os.Args[2:] {
		if arg == "--help" || arg == "-h" || arg == "help" {
			printUsage()
			return
		}
	}

	switch cmd {
	case "scan":
		runScan(false)
	case "rescan":
		runScan(true)
	case "reset-db":
		runResetDB()
	case "status":
		runStatus()
	case "paths":
		runPaths()
	case "version":
		fmt.Println("llm-catalog v0.1.0 (Phase 1)")
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println("Movie Catalog Utility — Go binary")
	fmt.Println()
	fmt.Println("Usage: catalog <command>")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  scan        Scan endpoints and populate the catalogue database")
	fmt.Println("  rescan      Efficient rescan — process only new/changed titles")
	fmt.Println("  reset-db    Delete the database and start over with an empty catalogue")
	fmt.Println("  status      Show catalogue summary")
	fmt.Println("  paths       Print resolved storage paths (database, assets, temp, logs)")
	fmt.Println("  version     Show binary version")
}

func runScan(rescanOnly bool) {
	cfg, err := config.Load("config.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}

	database, err := db.Open(cfg.Database.Path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to open database: %v\n", err)
		os.Exit(1)
	}
	defer database.Close()

	if err := db.Migrate(database); err != nil {
		fmt.Fprintf(os.Stderr, "failed to migrate database: %v\n", err)
		os.Exit(1)
	}

	// Wire up provider state manager (cooldown/retry system)
	psm := db.NewProviderStateManager(database)
	if err := psm.EnsureTables(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to ensure provider state tables: %v\n", err)
		os.Exit(1)
	}

	// Wire up LLM client
	llmCfg, err := llm.LoadLLMConfig(cfg.LLM.ConfigPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load llm config: %v\n", err)
		os.Exit(1)
	}
	llmClient := llm.NewClient(llmCfg, psm)

	// Wire up metadata enricher
	tmdb := metadata.NewTMDB(cfg.TMDB)
	omdb := metadata.NewOMDB(cfg.OMDB)
	fanart := metadata.NewFanart(cfg.FanartTV)
	watchmode := metadata.NewWatchmodeClient(cfg.Watchmode)
	trakt := metadata.NewTraktClient(cfg.Trakt)
	simkl := metadata.NewSimklClient(cfg.Simkl)

	enricher := metadata.NewEnricher(tmdb, omdb, fanart, watchmode, trakt, simkl, llmClient, psm, cfg.Scanner)

	// Wire up assets manager
	assetMgr := assets.NewManager(cfg.Assets)

	s := scanner.New(cfg, database, llmClient, enricher, assetMgr)
	if err := s.Scan(rescanOnly); err != nil {
		fmt.Fprintf(os.Stderr, "scan failed: %v\n", err)
		os.Exit(1)
	}
}

// runPaths prints the resolved storage locations so scripts and operators can
// discover where the catalogue actually lives instead of guessing about defaults
func runPaths() {
	cfg, err := config.Load("config.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}

	// Emit shell-friendly KEY=value lines so callers can eval or grep them.
	fmt.Printf("CATALOG_DB_PATH=%s\n", cfg.Database.Path)
	fmt.Printf("CATALOG_ASSETS_ROOT=%s\n", cfg.Assets.Root)
	fmt.Printf("CATALOG_TEMP_DIR=%s\n", cfg.Storage.TempDir)
	fmt.Printf("CATALOG_LOGS_DIR=%s\n", cfg.Storage.LogsDir)
	fmt.Printf("CATALOG_STATE_FILE=%s\n", cfg.Storage.StateFile)
	fmt.Printf("CATALOG_STORAGE_BASE=%s\n", cfg.Storage.BaseDir)

	for _, w := range cfg.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
}

func runResetDB() {
	cfg, err := config.Load("config.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}

	database, err := db.Open(cfg.Database.Path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to open database: %v\n", err)
		os.Exit(1)
	}
	defer database.Close()

	if err := db.Reset(database); err != nil {
		fmt.Fprintf(os.Stderr, "failed to reset database: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("database reset successfully")
}

func runStatus() {
	cfg, err := config.Load("config.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}

	database, err := db.Open(cfg.Database.Path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to open database: %v\n", err)
		os.Exit(1)
	}
	defer database.Close()

	stats, err := db.Stats(database)
	if err != nil {
		// A database that exists but was never migrated (status before the first
		// scan) is not an error condition worth a stack-trace-style message.
		if strings.Contains(err.Error(), "no such table") {
			fmt.Printf("Catalogue Status\n")
			fmt.Printf("================\n")
			fmt.Printf("Database %s has no catalogue yet — run `catalog scan` first.\n", cfg.Database.Path)
			fmt.Printf("Endpoints configured: %d\n", len(cfg.Endpoints))
			return
		}
		fmt.Fprintf(os.Stderr, "failed to read stats: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Catalogue Status\n")
	fmt.Printf("================\n")
	fmt.Printf("Movies (canonical): %d\n", stats["movies"])
	fmt.Printf("Versions:           %d\n", stats["versions"])
	fmt.Printf("Endpoints scanned:  %d\n", len(cfg.Endpoints))
	for _, ep := range cfg.Endpoints {
		fmt.Printf("  - %s (%s): %s\n", ep.ID, ep.Type, ep.Root)
	}
}
