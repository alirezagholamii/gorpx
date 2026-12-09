package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/metrics"
	"github.com/alirezagholamii/gorpx/internal/middleware"
	"github.com/alirezagholamii/gorpx/internal/proxy"
	"github.com/alirezagholamii/gorpx/internal/router"
)

func NewWithHealth(
	cfg config.Config,
) (*http.Server, []proxy.HealthRunner, error) {
	srv, runners, _, err := newApplication(config.ApplyDefaults(cfg))
	return srv, runners, err
}

func newApplication(
	cfg config.Config,
) (*http.Server, []proxy.HealthRunner, *metrics.Metrics, error) {
	if err := config.Validate(cfg); err != nil {
		return nil, nil, nil, fmt.Errorf("invalid configuration: %w", err)
	}

	readHeaderTimeout, err := time.ParseDuration(
		cfg.Server.ReadHeaderTimeout,
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse read header timeout: %w", err)
	}

	bodyReadTimeout, err := time.ParseDuration(cfg.Server.BodyReadTimeout)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse body read timeout: %w", err)
	}

	idleTimeout, err := time.ParseDuration(
		cfg.Server.IdleTimeout,
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse idle timeout: %w", err)
	}

	var collector *metrics.Metrics
	var observer middleware.RequestMetrics
	var trackUpstreams func(string, int) func(int, bool)
	if cfg.Server.Metrics != nil {
		collector = metrics.New()
		observer = collector
		trackUpstreams = collector.TrackUpstreams
	}
	routes, runners, err := router.NewWithHealthMetrics(cfg.Routes, trackUpstreams)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create router: %w", err)
	}

	if limit := cfg.Server.RateLimit; limit != nil {
		routes = middleware.RateLimit(routes, int(limit.RequestsPerSecond), int(limit.Burst), int(*limit.MaxClients))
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
	return &http.Server{
		Addr:              cfg.Server.Address,
		Handler:           middleware.LoggingWithMetrics(handler, slog.Default(), observer),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    cfg.Server.MaxHeaderBytes,
	}, runners, collector, nil
}

func New(cfg config.Config) (*http.Server, error) {
	for _, route := range cfg.Routes {
		if route.HealthCheck != nil {
			return nil, fmt.Errorf("route %q: health_check requires server.NewWithHealth()", route.Path)
		}
	}

	srv, _, err := NewWithHealth(cfg)
	return srv, err
}
