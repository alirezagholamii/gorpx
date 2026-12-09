package server

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/proxy"
)

// NewWithManagement builds the application server and, when enabled, its
// separate metrics server. The caller owns both listeners and the health runners.
func NewWithManagement(cfg config.Config) (app, management *http.Server, runners []proxy.HealthRunner, err error) {
	cfg = config.ApplyDefaults(cfg)
	app, runners, collector, err := newApplication(cfg)
	if err != nil || collector == nil {
		return app, nil, runners, err
	}

	scrape := promhttp.HandlerFor(collector.Registry, promhttp.HandlerOpts{})
	management = &http.Server{
		Addr: cfg.Server.Metrics.Address,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.EscapedPath() != "/metrics" {
				http.NotFound(w, r)
				return
			}
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
				return
			}
			scrape.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout:            5 * time.Second,
		ReadTimeout:                  5 * time.Second,
		WriteTimeout:                 10 * time.Second,
		IdleTimeout:                  30 * time.Second,
		MaxHeaderBytes:               16 << 10,
		DisableGeneralOptionsHandler: true,
	}
	return app, management, runners, nil
}
