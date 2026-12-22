package server

import (
	"fmt"
	"net/http"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/metrics"
	"github.com/alirezagholamii/gorpx/internal/proxy"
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

	settings, err := settingsFor(cfg.Server)
	if err != nil {
		return nil, nil, nil, err
	}
	var collector *metrics.Metrics
	if cfg.Server.Metrics != nil {
		collector = metrics.New()
	}
	gen, err := newGeneration(cfg, settings, collector, nil)
	if err != nil {
		return nil, nil, nil, err
	}

	manager := &runtimeManager{}
	manager.publish(gen)
	return &http.Server{
		Addr:              settings.address,
		Handler:           manager,
		ReadHeaderTimeout: settings.readHeaderTimeout,
		IdleTimeout:       settings.idleTimeout,
		MaxHeaderBytes:    settings.maxHeaderBytes,
	}, gen.routes.Runners, collector, nil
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
