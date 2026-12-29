// Command server runs the self-healing canary app.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Ritik-Raj-Gupta/self-healing-canary-app/internal/chaos"
	"github.com/Ritik-Raj-Gupta/self-healing-canary-app/internal/config"
	"github.com/Ritik-Raj-Gupta/self-healing-canary-app/internal/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	go func() {
		// After the first signal, restore default handling so a second one
		// kills the process without waiting for the drain.
		<-ctx.Done()
		stop()
	}()

	if err := run(ctx, log, os.LookupEnv, nil); err != nil {
		log.Error("server exited", "error", err)
		os.Exit(1)
	}
}

// run serves until ctx is cancelled, then drains and shuts down. onListen, if
// not nil, is called with the bound address once the server is listening.
func run(ctx context.Context, log *slog.Logger, lookup func(string) (string, bool), onListen func(net.Addr)) error {
	cfg, err := config.Load(lookup, version)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	injector, err := chaos.New(chaos.Settings{
		ErrorRate: cfg.ErrorRate,
		LatencyMS: cfg.Latency.Milliseconds(),
	})
	if err != nil {
		return fmt.Errorf("chaos: %w", err)
	}

	srv := server.New(server.Options{
		Version:    cfg.Version,
		AdminToken: cfg.AdminToken,
		Chaos:      injector,
		Logger:     log,
	})

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.Port))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      75 * time.Second, // above the 60s maximum injected latency
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("server starting",
			"addr", ln.Addr().String(),
			"version", cfg.Version,
			"error_rate", cfg.ErrorRate,
			"latency_ms", cfg.Latency.Milliseconds(),
			"admin_enabled", cfg.AdminToken != "",
		)
		errCh <- httpServer.Serve(ln)
	}()
	if onListen != nil {
		onListen(ln.Addr())
	}

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	// Fail readiness first so Kubernetes removes the pod from its endpoints,
	// then wait for that to propagate before refusing new connections.
	log.Info("shutdown signal received, draining", "delay", cfg.ShutdownDelay.String())
	srv.SetReady(false)
	time.Sleep(cfg.ShutdownDelay)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("server stopped")
	return nil
}
