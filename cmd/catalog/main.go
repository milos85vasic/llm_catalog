package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"

	"llm-catalog/internal/assets"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/metadata"
	"llm-catalog/internal/providerruntime"
	"llm-catalog/internal/providers"
	"llm-catalog/internal/scanner"
	"llm-catalog/pkg/provider"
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
	case "providers":
		runProviders()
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
	fmt.Println("  providers   List providers, or enable/disable/re-prioritise one")
	fmt.Println("  version     Show binary version")
}

// buildProviderRegistry builds the provider registry the scanner, the API and the
// providers command all share.
//
// The same function is used everywhere on purpose: enablement and priority are stored
// once, in the database, and every entry point has to read them through the same wiring
// or the commands will disagree about which providers a scan may call. Load applies the
// operator's persisted overrides on top of the registered defaults, so a provider
// disabled yesterday is still disabled today.
func buildProviderRegistry(
	ctx context.Context,
	cfg *config.Config,
	database *sql.DB,
	executor providers.Option,
) (*provider.Registry, error) {
	registry := provider.NewRegistry(db.NewProviderSettingsStore(database))
	if err := providerruntime.RegisterDefaults(ctx, registry, cfg,
		providerruntime.HealthFromDatabase(database), executor); err != nil {
		return nil, err
	}
	if err := registry.Load(ctx); err != nil {
		return nil, fmt.Errorf("load provider settings: %w", err)
	}
	return registry, nil
}

// openProviderRegistry loads the configuration, opens the catalogue database, and returns
// the registry together with the function that closes it.
//
// The registry is the only thing the providers command asks about enablement. Printing a
// second opinion computed from the config file would create a second source of truth for
// a fact the database already holds.
func openProviderRegistry(ctx context.Context) (*provider.Registry, func()) {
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

	// The provider settings live in a table, so a database that was never scanned has to
	// be migrated before it can hold an override.
	if err := db.Migrate(database); err != nil {
		database.Close()
		fmt.Fprintf(os.Stderr, "failed to migrate database: %v\n", err)
		os.Exit(1)
	}

	registry, err := buildProviderRegistry(ctx, cfg, database, providerruntime.DatabaseChatExecutor(database, cfg))
	if err != nil {
		database.Close()
		fmt.Fprintf(os.Stderr, "failed to build provider registry: %v\n", err)
		os.Exit(1)
	}
	return registry, func() { database.Close() }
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

	// The registry is what decides whether a provider may be called at all. Building it
	// here (rather than letting the enricher guess) is what makes `catalog providers
	// disable <id>` and PATCH /api/v1/providers/{id} take effect on the next movie, with
	// no restart and no second copy of the operator's decision.
	ctx := context.Background()
	registry, err := buildProviderRegistry(ctx, cfg, database,
		providers.WithLLMChatExecutor(providers.IdentificationChat(llmClient)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to build provider registry: %v\n", err)
		os.Exit(1)
	}

	// Wire up metadata enricher
	tmdb := metadata.NewTMDB(cfg.TMDB)
	omdb := metadata.NewOMDB(cfg.OMDB)
	fanart := metadata.NewFanart(cfg.FanartTV)
	watchmode := metadata.NewWatchmodeClient(cfg.Watchmode)
	trakt := metadata.NewTraktClient(cfg.Trakt)
	simkl := metadata.NewSimklClient(cfg.Simkl)

	enricher := metadata.NewEnricher(tmdb, omdb, fanart, watchmode, trakt, simkl, llmClient, psm, cfg.Scanner)
	enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))

	// Wire up assets manager
	assetMgr := assets.NewManager(cfg.Assets)

	s := scanner.New(cfg, database, llmClient, enricher, assetMgr)
	if err := s.Scan(rescanOnly); err != nil {
		fmt.Fprintf(os.Stderr, "scan failed: %v\n", err)
		os.Exit(1)
	}
}

// runProviders dispatches the operator's provider switches.
//
// Enablement and priority are persisted (pkg/provider writes through the settings store
// before it changes memory), so these commands configure every later scan and the API,
// not just the process that ran them.
func runProviders() {
	args := os.Args[2:]
	if len(args) == 0 {
		printProvidersUsage()
		os.Exit(1)
	}

	switch args[0] {
	case "list":
		runProvidersList(args[1:])
	case "enable":
		runProviderEnablement(args[1:], true)
	case "disable":
		runProviderEnablement(args[1:], false)
	case "priority":
		runProviderPriority(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown providers subcommand %q\n\n", args[0])
		printProvidersUsage()
		os.Exit(1)
	}
}

func printProvidersUsage() {
	fmt.Fprintln(os.Stderr, "Usage: catalog providers <subcommand>")
	fmt.Fprintln(os.Stderr)
	fmt.Fprintln(os.Stderr, "Subcommands:")
	fmt.Fprintln(os.Stderr, "  list                 Show every registered provider with its state")
	fmt.Fprintln(os.Stderr, "  enable <id>          Let scans call this provider")
	fmt.Fprintln(os.Stderr, "  disable <id>         Stop scans from calling this provider (it stays listed)")
	fmt.Fprintln(os.Stderr, "  priority <id> <int>  Set the selection priority (lower is called first)")
}

// runProvidersList prints every registered provider, enabled or not.
//
// A disabled provider stays in this list on purpose: hiding it would leave an operator
// unable to discover that it exists, let alone re-enable it.
func runProvidersList(args []string) {
	if len(args) > 0 {
		fmt.Fprintf(os.Stderr, "catalog providers list takes no arguments, got %q\n", args[0])
		os.Exit(1)
	}

	ctx := context.Background()
	registry, closeDatabase := openProviderRegistry(ctx)
	defer closeDatabase()

	views := registry.List(ctx)

	enabledCount := 0
	for _, view := range views {
		if view.Enabled {
			enabledCount++
		}
	}

	fmt.Printf("Providers (%d registered, %d enabled)\n", len(views), enabledCount)
	fmt.Printf("%-12s %-9s %-9s %-8s %s\n", "ID", "ENABLED", "PRIORITY", "SOURCE", "HEALTH")
	for _, view := range views {
		printProviderRow(view)
	}
}

// runProviderEnablement handles `providers enable|disable <id>`.
func runProviderEnablement(args []string, enabled bool) {
	action := "enable"
	if !enabled {
		action = "disable"
	}
	if len(args) != 1 {
		fmt.Fprintf(os.Stderr, "catalog providers %s requires exactly one provider id\n\n", action)
		printProvidersUsage()
		os.Exit(1)
	}
	id := args[0]

	ctx := context.Background()
	registry, closeDatabase := openProviderRegistry(ctx)
	defer closeDatabase()

	if _, found := registry.Get(ctx, id); !found {
		exitUnknownProvider(ctx, registry, id)
	}

	if err := registry.SetEnabled(ctx, id, enabled); err != nil {
		fmt.Fprintf(os.Stderr, "failed to %s provider %q: %v\n", action, id, err)
		os.Exit(1)
	}

	view, found := registry.Get(ctx, id)
	if !found {
		fmt.Fprintf(os.Stderr, "provider %q disappeared from the registry while it was being %sd\n", id, action)
		os.Exit(1)
	}

	fmt.Printf("provider %s %s\n", id, enabledWord(view.Enabled))
	printProviderRow(view)
}

// runProviderPriority handles `providers priority <id> <int>`.
func runProviderPriority(args []string) {
	if len(args) != 2 {
		fmt.Fprintf(os.Stderr, "catalog providers priority requires a provider id and an integer priority\n\n")
		printProvidersUsage()
		os.Exit(1)
	}
	id := args[0]

	priority, err := strconv.Atoi(args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "priority must be an integer, got %q\n", args[1])
		os.Exit(1)
	}

	ctx := context.Background()
	registry, closeDatabase := openProviderRegistry(ctx)
	defer closeDatabase()

	if _, found := registry.Get(ctx, id); !found {
		exitUnknownProvider(ctx, registry, id)
	}

	if err := registry.SetPriority(ctx, id, priority); err != nil {
		fmt.Fprintf(os.Stderr, "failed to set priority of provider %q: %v\n", id, err)
		os.Exit(1)
	}

	view, found := registry.Get(ctx, id)
	if !found {
		fmt.Fprintf(os.Stderr, "provider %q disappeared from the registry while its priority was being set\n", id)
		os.Exit(1)
	}

	fmt.Printf("provider %s priority %d\n", id, view.Priority)
	printProviderRow(view)
}

// exitUnknownProvider reports a mistyped id as a client error, naming the ids that do
// exist so the fix does not require reading source or the config file.
func exitUnknownProvider(ctx context.Context, registry *provider.Registry, id string) {
	fmt.Fprintf(os.Stderr, "unknown provider id %q\n", id)

	known := make([]string, 0, registry.Len())
	for _, view := range registry.List(ctx) {
		known = append(known, view.ID)
	}
	if len(known) > 0 {
		fmt.Fprintf(os.Stderr, "known providers: %s\n", strings.Join(known, ", "))
	}
	os.Exit(1)
}

// printProviderRow prints one provider in the same shape `providers list` uses, so an
// action and a listing can be read the same way.
func printProviderRow(view provider.View) {
	fmt.Printf("%-12s %-9s %-9d %-8s %s\n",
		view.ID, enabledWord(view.Enabled), view.Priority, view.Source, healthSummary(view.Health))
}

// enabledWord renders a switch as the word an operator thinks in.
func enabledWord(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

// healthSummary renders a provider's health with the reason attached.
//
// The reason is printed whenever the provider supplies one: a bare state such as
// "disabled" would leave the operator to work out what to fix, which is exactly what the
// reason field exists to prevent.
func healthSummary(health provider.Health) string {
	state := string(health.State)
	if state == "" {
		state = string(provider.HealthUnknown)
	}
	reason := strings.TrimSpace(health.Reason)
	if reason == "" {
		return state
	}
	return state + ": " + reason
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
