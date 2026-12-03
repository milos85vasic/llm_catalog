package main

// The Gin HTTP server: registry construction, provider endpoints, and the
// catalogue routes.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"llm-catalog/internal/api/v1"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/providerruntime"
	"llm-catalog/pkg/provider"
)

func main() {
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

	router := gin.New()
	router.Use(gin.Logger())
	router.Use(gin.Recovery())

	// The registry owns provider enablement and priority, so it is built from the same
	// configuration and the same database the scanner uses: the seven built-in adapters
	// at their configured priorities, backed by the settings store that persists
	// operator overrides. Building it empty (the previous state) served an honest 200
	// with an empty list, which told an operator nothing about the providers actually
	// in the build.
	registry := provider.NewRegistry(db.NewProviderSettingsStore(database))
	// Health comes from the state the pipeline already persisted: cheaper and truer than
	// probing a provider on every admin page load, and it cannot trip a rate limit itself.
	if err := providerruntime.RegisterDefaults(context.Background(), registry, cfg,
		providerruntime.HealthFromDatabase(database),
		providerruntime.DatabaseChatExecutor(database, cfg)); err != nil {
		fmt.Fprintf(os.Stderr, "failed to register providers: %v\n", err)
		os.Exit(1)
	}
	// Persisted operator overrides are loaded before the server starts serving, so a
	// provider the operator disabled stays disabled across a restart.
	if err := registry.Load(context.Background()); err != nil {
		fmt.Fprintf(os.Stderr, "failed to load provider settings: %v\n", err)
		os.Exit(1)
	}
	providerAPI := v1.NewProviderAPI(registry).
		WithFailureReset(func(ctx context.Context, id string) error {
			return providerruntime.ClearFailureState(ctx, database, id)
		})

	// Health check
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// API v1 routes
	v1group := router.Group("/api/v1")
	{
		v1group.GET("/movies", v1.HandleListMovies(database))
		v1group.GET("/movies/:id", v1.HandleGetMovie(database))
		v1group.GET("/movies/:id/versions", v1.HandleGetMovieVersions(database))
		v1group.GET("/versions/:id", v1.HandleGetVersion(database))
		v1group.GET("/versions/:id/streams", v1.HandleGetVersionStreams(database))
		v1group.GET("/search", v1.HandleSearchMovies(database))
		v1group.GET("/stats", v1.HandleStats(database))

		// Provider state monitoring endpoints
		v1group.GET("/provider-states", v1.HandleProviderStates(database))

		// Provider inspection and configuration endpoints. Additive: neither
		// /health nor /provider-states changes shape.
		v1group.GET("/providers", providerAPI.List)
		v1group.GET("/providers/:id", providerAPI.Get)
		v1group.PATCH("/providers/:id", providerAPI.Patch)

		// Cover artwork endpoints
		v1group.GET("/covers/:movie_id", v1.HandleCover(database, cfg.Assets.Root))
		v1group.GET("/artwork/:movie_id/:type", v1.HandleArtwork(database, cfg.Assets.Root))

		// Individual movie re-processing endpoint
		v1group.POST("/movies/:id/reprocess", v1.HandleReprocessMovie(database))
	}

	addr := os.Getenv("CATALOG_API_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	slog.Info("starting API server", "addr", addr)

	// HTTP/2 via h2c (cleartext HTTP/2 for development)
	// For production HTTP/3, use quic-go with TLS
	h2server := &http.Server{
		Addr:    addr,
		Handler: h2c.NewHandler(router, &http2.Server{}),
	}

	if err := h2server.ListenAndServe(); err != nil {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}
