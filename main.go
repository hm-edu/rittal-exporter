// Command rittal-exporter exposes the sensors of Rittal CMC III based units
// (CMC, PDU, LCP, ...) as Prometheus metrics.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("Exiting", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	var (
		configFile    = flag.String("config.file", "", "Path to the config file (default: config.yaml in /etc/rittal-exporter/ or the working directory)")
		listenAddress = flag.String("web.listen-address", ":9191", "Address to listen on")
		refresh       = flag.Duration("discovery.refresh-interval", 0, "Interval at which the sensors of a unit are rediscovered, e.g. 1h (0 = only at startup)")
		showVersion   = flag.Bool("version", false, "Print the version and exit")
	)
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return nil
	}

	cfg, err := loadConfig(*configFile)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	exp := newExporter(cfg, dialSNMP, logger, *refresh)
	go func() {
		exp.runDiscovery(ctx)
		logger.Info("Discovery finished")
	}()

	server := &http.Server{
		Addr:              *listenAddress,
		Handler:           exp.handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.ListenAndServe() }()
	logger.Info("Listening", "address", *listenAddress, "version", version, "targets", len(cfg.Targets))

	select {
	case err := <-serverErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	logger.Info("Shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
