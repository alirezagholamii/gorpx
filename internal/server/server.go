package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/middleware"
	"github.com/alirezagholamii/gorpx/internal/proxy"
	"github.com/alirezagholamii/gorpx/internal/router"
)

func NewWithHealth(
	cfg config.Config,
) (*http.Server, []proxy.HealthRunner, error) {
	cfg = config.ApplyDefaults(cfg)

	if err := config.Validate(cfg); err != nil {
		return nil, nil, fmt.Errorf("invalid configuration: %w", err)
	}

	readHeaderTimeout, err := time.ParseDuration(
		cfg.Server.ReadHeaderTimeout,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("parse read header timeout: %w", err)
	}

	bodyReadTimeout, err := time.ParseDuration(cfg.Server.BodyReadTimeout)
	if err != nil {
		return nil, nil, fmt.Errorf("parse body read timeout: %w", err)
	}

	idleTimeout, err := time.ParseDuration(
		cfg.Server.IdleTimeout,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("parse idle timeout: %w", err)
	}

	routes, runners, err := router.NewWithHealth(cfg.Routes)
	if err != nil {
		return nil, nil, fmt.Errorf("create router: %w", err)
	}

	if limit := cfg.Server.RateLimit; limit != nil {
		routes = middleware.RateLimit(routes, int(limit.RequestsPerSecond), int(limit.Burst), int(*limit.MaxClients))
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "Hello from Gorpx!")
	})

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "OK")
	})

	mux.Handle("/", routes)

	return &http.Server{
		Addr: cfg.Server.Address,
		Handler: middleware.Logging(
			middleware.RequestID(
				middleware.BodyReadTimeout(
					middleware.BodyLimit(mux, cfg.Server.MaxBodyBytes),
					bodyReadTimeout,
				),
			),
			slog.Default(),
		),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    cfg.Server.MaxHeaderBytes,
	}, runners, nil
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
