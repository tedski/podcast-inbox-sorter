// Command podcast-inbox-sorter watches a podcast inbox and imports mp3/m4a
// files into the Plex podcast library.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	// Embed the IANA timezone database so TZ works in distroless images.
	_ "time/tzdata"

	"github.com/tedski/podcast-inbox-sorter/internal/app"
	"github.com/tedski/podcast-inbox-sorter/internal/config"
	"github.com/tedski/podcast-inbox-sorter/internal/health"
	"github.com/tedski/podcast-inbox-sorter/internal/observability"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "--version", "version":
			fmt.Println(observability.Version)
			return 0
		case "healthcheck", "--healthcheck":
			return runHealthcheck()
		case "run":
		default:
			fmt.Fprintf(os.Stderr, "usage: podcast-inbox-sorter [run|healthcheck|--version]\n")
			return 2
		}
	}

	cfg, err := config.FromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	tel, err := observability.New(cfg, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "telemetry: %v\n", err)
		return 1
	}
	logger := tel.Logger

	a, err := app.New(cfg, logger)
	if err != nil {
		logger.Error("startup failed", "error", err)
		_ = shutdownTelemetry(tel)
		return 1
	}
	a.SetTelemetry(tel)
	defer func() { _ = a.Close() }()

	var srv *http.Server
	if cfg.MetricsAddr != "" {
		mux := http.NewServeMux()
		mux.Handle("/metrics", tel.Metrics.Handler())
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			if err := health.Check(cfg.HealthcheckFile, health.MaxAge(cfg.RescanInterval), time.Now()); err != nil {
				http.Error(w, "unhealthy: "+err.Error(), http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok\n"))
		})
		ln, lerr := net.Listen("tcp", cfg.MetricsAddr)
		if lerr != nil {
			logger.Error("metrics listen failed", "error", lerr, "addr", cfg.MetricsAddr)
			_ = shutdownTelemetry(tel)
			return 1
		}
		srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
				logger.Error("metrics server error", "error", serr)
			}
		}()
	}

	logger.Info("starting",
		"version", observability.Version,
		"inbox", cfg.InboxDir,
		"outbox", cfg.OutboxDir,
		"dry_run", cfg.DryRun,
		"workers", cfg.Workers,
		"metrics_addr", cfg.MetricsAddr,
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	runErr := a.Run(ctx)

	if srv != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(sctx)
		cancel()
	}
	if ferr := shutdownTelemetry(tel); ferr != nil {
		logger.Warn("telemetry shutdown", "error", ferr)
	}
	if runErr != nil {
		logger.Error("service stopped with error", "error", runErr)
		return 1
	}
	logger.Info("stopped")
	return 0
}

func runHealthcheck() int {
	cfg, err := config.FromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck: config: %v\n", err)
		return 1
	}
	if err := health.Check(cfg.HealthcheckFile, health.MaxAge(cfg.RescanInterval), time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
		return 1
	}
	return 0
}

func shutdownTelemetry(tel *observability.Telemetry) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return tel.Shutdown(ctx)
}
