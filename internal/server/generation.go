package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/metrics"
	"github.com/alirezagholamii/gorpx/internal/middleware"
	"github.com/alirezagholamii/gorpx/internal/proxy"
	"github.com/alirezagholamii/gorpx/internal/router"
)

// generation owns one application handler chain and its configured routes.
type generation struct {
	http.Handler
	id           uint64
	cancelHealth context.CancelFunc
	workers      sync.WaitGroup
	requests     sync.WaitGroup
	routes       *router.Router
	settings     processSettings
	limiter      *middleware.RateLimiter
	collector    *metrics.Metrics
	probes       metrics.ProbeBindings
}

// newGeneration expects a defaulted, validated configuration. The caller
// starts health runners only after the listeners have been bound.
func newGeneration(
	cfg config.Config,
	settings processSettings,
	collector *metrics.Metrics,
	previous *middleware.RateLimiter,
) (*generation, error) {
	gen := &generation{settings: settings, collector: collector}
	bodyReadTimeout, err := time.ParseDuration(cfg.Server.BodyReadTimeout)
	if err != nil {
		return nil, fmt.Errorf("parse body read timeout: %w", err)
	}

	var observer middleware.RequestMetrics
	var trackUpstreams func(string, int) func(int, bool)
	if collector != nil {
		observer = collector
		trackUpstreams = gen.probes.Prepare
	}
	built, err := router.Build(cfg.Routes, trackUpstreams)
	if err != nil {
		return nil, fmt.Errorf("create router: %w", err)
	}

	var routes http.Handler = built
	if limit := cfg.Server.RateLimit; limit != nil {
		rate, burst, clients := int(limit.RequestsPerSecond), int(limit.Burst), int(*limit.MaxClients)
		gen.limiter = previous
		if previous == nil || !previous.Matches(rate, burst, clients) {
			gen.limiter = middleware.NewRateLimiter(rate, burst, clients)
		}
		routes = gen.limiter.Wrap(routes)
	}

	mux := http.NewServeMux()

	mux.Handle("GET /{$}", middleware.WithMetricRoute("greeting", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "Hello from Gorpx!")
	})))

	mux.Handle("GET /health", middleware.WithMetricRoute("health", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "OK")
	})))

	mux.Handle("/", routes)

	handler := middleware.RequestID(
		middleware.BodyReadTimeout(
			middleware.BodyLimit(mux, cfg.Server.MaxBodyBytes),
			bodyReadTimeout,
		),
	)
	gen.Handler = middleware.LoggingWithMetrics(handler, slog.Default(), observer)
	gen.routes = built
	return gen, nil
}

// activateMetrics runs once at publication, before any runner starts.
func (g *generation) activateMetrics() {
	if g.collector != nil {
		g.probes.Activate(g.collector)
	}
}

func (g *generation) CloseIdleConnections() {
	g.routes.CloseIdleConnections()
}

// Probes have their own cancellation scope. Stopping probes freezes selector
// eligibility without cancelling any requests or upgraded connections.
func (g *generation) startHealth(runners []proxy.HealthRunner) {
	ctx, cancel := context.WithCancel(context.Background())
	g.cancelHealth = cancel
	for _, runner := range runners {
		g.workers.Go(func() { runner.Run(ctx) })
	}
}

func (g *generation) drain() {
	started := time.Now()
	g.workers.Wait()
	g.requests.Wait()
	g.CloseIdleConnections()
	slog.Info("runtime generation released", "generation", g.id, "drain_duration_ms", time.Since(started).Milliseconds())
}
