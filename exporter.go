package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// discoveryRetryInterval is the pause before a failed discovery is retried.
const discoveryRetryInterval = time.Minute

// exporter serves the metrics of all configured units.
type exporter struct {
	cfg    *Config
	dial   dialFunc
	logger *slog.Logger
	// refresh is the interval at which units are rediscovered. Zero means
	// a unit is discovered only once.
	refresh time.Duration

	mu          sync.RWMutex
	inventories map[string]*inventory // by host
}

func newExporter(cfg *Config, dial dialFunc, logger *slog.Logger, refresh time.Duration) *exporter {
	return &exporter{
		cfg:         cfg,
		dial:        dial,
		logger:      logger,
		refresh:     refresh,
		inventories: map[string]*inventory{},
	}
}

// runDiscovery discovers all configured units concurrently and keeps doing so
// until every unit is known (and forever, if a refresh interval is set). It
// returns when ctx is done or there is nothing left to do.
func (e *exporter) runDiscovery(ctx context.Context) {
	var wg sync.WaitGroup
	started := map[string]struct{}{}
	for _, t := range e.cfg.Targets {
		if _, dup := started[t.Host]; dup {
			continue
		}
		started[t.Host] = struct{}{}
		wg.Go(func() { e.discoverLoop(ctx, t.Host) })
	}
	wg.Wait()
}

func (e *exporter) discoverLoop(ctx context.Context, host string) {
	logger := e.logger.With("device", host)
	for {
		start := time.Now()
		wait := e.refresh
		inv, err := e.discoverHost(ctx, host)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Error("Discovery failed, will retry", "err", err, "retry_in", discoveryRetryInterval.String())
			wait = discoveryRetryInterval
		} else {
			e.mu.Lock()
			e.inventories[host] = inv
			e.mu.Unlock()
			logger.Info("Discovered device",
				"values", len(inv.values),
				"statuses", len(inv.statuses),
				"duration_seconds", time.Since(start).Seconds())
		}
		if wait <= 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (e *exporter) discoverHost(ctx context.Context, host string) (*inventory, error) {
	s, err := e.dial(ctx, host, e.cfg.Community)
	if err != nil {
		return nil, err
	}
	defer s.Close() //nolint:errcheck // nothing to do about a failed close of a UDP socket
	return discover(s)
}

func (e *exporter) inventory(host string) *inventory {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.inventories[host]
}

// handler returns the HTTP API: every path scrapes the unit named by the
// "target" query parameter, as in the multi-target exporter pattern.
func (e *exporter) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /-/healthy", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("OK\n"))
	})
	mux.HandleFunc("GET /", e.probe)
	return mux
}

func (e *exporter) probe(w http.ResponseWriter, r *http.Request) {
	names := r.URL.Query()["target"]
	if len(names) != 1 || names[0] == "" {
		http.Error(w, "'target' parameter must be specified once", http.StatusBadRequest)
		return
	}
	target, ok := e.cfg.find(names[0])
	if !ok {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	registry := prometheus.NewRegistry()
	registry.MustRegister(&collector{
		ctx:       r.Context(),
		target:    target,
		community: e.cfg.Community,
		inventory: e.inventory(target.Host),
		dial:      e.dial,
		logger:    e.logger.With("device", target.Host),
	})
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(w, r)
}
