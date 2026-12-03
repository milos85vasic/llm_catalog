package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"llm-catalog/internal/assets"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/metadata"
	"llm-catalog/internal/providerruntime"
	"llm-catalog/internal/providers"
	"llm-catalog/internal/scanner"
	"llm-catalog/pkg/provider"
	"os"
	"strconv"
	"strings"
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
	case "plugin":
		runPlugin(os.Args[2:])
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
// clearFailureState clears a provider's persisted cooldown after it is switched on.
//
// It opens its own database handle because the enable path already owns one through
// openProviderRegistry, which returns only the registry. Re-opening is cheap and keeps the
// helper usable on its own.
func clearFailureState(ctx context.Context, providerID string) error {
	cfg, err := config.LoadDefault()
	if err != nil {
		return err
	}
	database, err := db.Open(cfg.Database.Path)
	if err != nil {
		return err
	}
	defer database.Close()

	return providerruntime.ClearFailureState(ctx, database, providerID)
}

func openProviderRegistry(ctx context.Context) (*provider.Registry, func()) {
	cfg, err := config.LoadDefault()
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
	cfg, err := config.LoadDefault()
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
	// Providers supplied from outside this binary are discovered through the registry and
	// handed to the pipeline. Without this the ladder can only ever reach the providers it
	// names by constant, so an operator's external provider would be configured, listed and
	// enabled while never being asked anything.
	enricher.SetExternalProviders(providerruntime.ExternalProviders(ctx, registry))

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
	case "probe":
		runProviderProbe(args[1:])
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

	// Enabling asserts "this should work now", so a cooldown left over from the failure the
	// operator just fixed must not keep the provider uncalled. The API does the same thing;
	// the two paths must agree or an operator gets different behaviour from the same intent.
	if enabled {
		if err := clearFailureState(ctx, id); err != nil {
			fmt.Fprintf(os.Stderr, "warning: enabled %q but could not clear its failure state: %v\n", id, err)
		}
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
	cfg, err := config.LoadDefault()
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
	cfg, err := config.LoadDefault()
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
	cfg, err := config.LoadDefault()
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

// runProviderProbe asks one provider to search, and prints exactly what came back.
//
// Why this exists: "is the provider working?" is otherwise answerable only by running a
// full scan and inferring from the database, which conflates the provider with the scanner,
// the fallback chain and the acceptance rules. A probe isolates one provider and one call,
// so a broken base URL, a rejected credential, and a provider that answers nothing are three
// distinguishable outcomes instead of one silent skip.
//
// It is read-only: it calls the provider and reports. Nothing is written to the catalogue.
func runProviderProbe(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: catalog providers probe <provider-id> [--tmdb N | --title T [--year Y]]")
		os.Exit(1)
	}
	providerID := args[0]

	fs := flag.NewFlagSet("providers probe", flag.ExitOnError)
	tmdbID := fs.Int("tmdb", 0, "TMDB id to ask about")
	title := fs.String("title", "", "title to search for")
	year := fs.Int("year", 0, "release year to narrow the search")
	if err := fs.Parse(args[1:]); err != nil {
		os.Exit(1)
	}
	if *tmdbID <= 0 && strings.TrimSpace(*title) == "" {
		fmt.Fprintln(os.Stderr, "probe needs --tmdb or --title")
		os.Exit(1)
	}

	ctx := context.Background()
	registry, closeDatabase := openProviderRegistry(ctx)
	defer closeDatabase()

	view, ok := registry.Get(ctx, providerID)
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown provider %q. Registered:", providerID)
		for _, v := range registry.List(ctx) {
			fmt.Fprintf(os.Stderr, " %s", v.ID)
		}
		fmt.Fprintln(os.Stderr)
		os.Exit(1)
	}

	fmt.Printf("provider  %s (%s %s, source=%s)\n", view.ID, view.Name, view.Version, view.Source)
	fmt.Printf("enabled   %t\n", view.Enabled)
	fmt.Printf("health    %s", view.Health.State)
	if view.Health.Reason != "" {
		fmt.Printf(" — %s", view.Health.Reason)
	}
	fmt.Println()

	if !view.Enabled {
		// Still call it: an operator probing a provider wants to know whether it works before
		// switching it on, and the health line above already says it is off.
		fmt.Println("note      provider is disabled in configuration; probing it anyway")
	}

	// Resolve the implementation. Lookup ignores enablement on purpose: probing a provider
	// that is switched off is the normal case, since every new provider starts that way.
	impl, ok := registry.Lookup(providerID)
	if !ok {
		fmt.Fprintf(os.Stderr, "provider %q is registered but has no implementation\n", providerID)
		os.Exit(1)
	}

	ref := provider.Ref{TMDBID: *tmdbID, Title: strings.TrimSpace(*title), Year: *year}
	query := provider.Query{TMDBID: *tmdbID, Title: strings.TrimSpace(*title), Year: *year}

	// Dispatch by capability. Providers are not interchangeable: Simkl reports
	// availability, Fanart supplies artwork, and asking any of them to "search" would report
	// a capability gap that is not a fault.
	switch typed := impl.(type) {
	case provider.Searcher:
		candidates, err := typed.Search(ctx, query)
		if err != nil {
			fmt.Printf("result    ERROR: %v\n", err)
			os.Exit(1)
		}
		if len(candidates) == 0 {
			// A no-match is a healthy answer, not a failure: saying so prevents it being
			// read as one, which is the distinction the whole provider layer depends on.
			fmt.Println("result    no candidates (a healthy no-match, not a failure)")
			return
		}
		fmt.Printf("result    %d candidate(s)\n", len(candidates))
		for i, c := range candidates {
			fmt.Printf("  [%d] %s (%d) tmdb=%d imdb=%s provider=%s\n",
				i+1, c.Title, c.Year, c.TMDBID, orDash(c.IMDbID), c.ProviderID)
			if strings.TrimSpace(c.Overview) != "" {
				fmt.Printf("      %s\n", truncate(c.Overview, 120))
			}
		}

	case provider.Detailer:
		record, err := typed.Details(ctx, ref)
		if err != nil {
			fmt.Printf("result    ERROR: %v\n", err)
			os.Exit(1)
		}
		if record == nil {
			fmt.Println("result    no record (a healthy no-match, not a failure)")
			return
		}
		fmt.Printf("result    %s (%d), tmdb=%d imdb=%s runtime=%d\n",
			record.Title, record.Year, record.TMDBID, orDash(record.IMDbID), record.Runtime)

	case provider.AvailabilityReporter:
		offers, err := typed.Availability(ctx, ref)
		if err != nil {
			fmt.Printf("result    ERROR: %v\n", err)
			os.Exit(1)
		}
		if len(offers) == 0 {
			fmt.Println("result    no offers (a healthy no-match, not a failure)")
			return
		}
		fmt.Printf("result    %d offer(s)\n", len(offers))
		for i, o := range offers {
			fmt.Printf("  [%d] %s region=%s type=%s price=%.2f\n",
				i+1, o.ProviderName, orDash(o.Region), orDash(o.OfferType), o.Price)
		}

	case provider.ArtworkLister:
		art, err := typed.Artwork(ctx, ref)
		if err != nil {
			fmt.Printf("result    ERROR: %v\n", err)
			os.Exit(1)
		}
		if len(art) == 0 {
			fmt.Println("result    no artwork (a healthy no-match, not a failure)")
			return
		}
		fmt.Printf("result    %d image(s)\n", len(art))
		for i, a := range art {
			fmt.Printf("  [%d] %s %dx%d %s\n", i+1, orDash(a.Type), a.Width, a.Height, a.URL)
		}

	case provider.Chatter:
		fmt.Println("result    provider answers free-form prompts only; use it through the enricher")

	default:
		fmt.Printf("result    provider declares no capability this probe can exercise\n")
	}
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
