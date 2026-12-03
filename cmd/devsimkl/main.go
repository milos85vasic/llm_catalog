// Command devsimkl serves the local Simkl HTTP fixture.
//
// It exists so the Simkl provider can be enabled and exercised on demand, locally,
// while no valid Simkl application key is configured. See tools/devsimkl for the
// endpoints served and the caveats attached to the synthetic records.
//
// It is a development fixture and must never be targeted by a production configuration.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"llm-catalog/tools/simklfixture"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:19920", "listen address")
	flag.Parse()

	srv := &http.Server{
		Addr:              *addr,
		Handler:           simklfixture.NewHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		slog.Info("devsimkl fixture listening", "addr", *addr,
			"hint", "point simkl.base_url at this address, then enable the simkl provider")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("listen failed", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Warn("shutdown error", "error", err)
	}
}
