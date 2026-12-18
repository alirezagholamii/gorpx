package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func reloadFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private-config.yaml")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func prepareFromFile(g *generation, path string) (*generation, error) {
	cfg, err := config.LoadForReload(path)
	if err != nil {
		return nil, err
	}
	return g.prepareReload(cfg)
}

func startGeneration(t *testing.T, data string) *generation {
	t.Helper()
	cfg, err := config.Load(reloadFile(t, data))
	if err != nil {
		t.Fatal(err)
	}
	app, _, _, err := newApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g := app.Handler.(*runtimeManager).current
	t.Cleanup(g.CloseIdleConnections)
	return g
}

const proxyRoutes = `
routes:
  - path: /api/
    upstreams: ["http://localhost:3000"]
    health_check: {}
`

func TestPrepareReloadRestartRequired(t *testing.T) {
	for _, tt := range []struct{ name, before, after, fields string }{
		{"address", "", "", "server.address"},
		{"header timeout", "", "read_header_timeout: 6s", "server.read_header_timeout"},
		{"idle timeout", "", "idle_timeout: 30s", "server.idle_timeout"},
		{"header size", "", "max_header_bytes: 1000", "server.max_header_bytes"},
		{"enable metrics", "", "metrics: {}", "server.metrics"},
		{"disable metrics", "metrics: {}", "", "server.metrics"},
		{"metrics address", "metrics: {}", "metrics: {address: '127.0.0.1:9091'}", "server.metrics.address"},
		{"multiple", "", "idle_timeout: 30s\n  max_header_bytes: 1000", "server.idle_timeout, server.max_header_bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const server = "server:\n  address: ':8080'\n  "
			current := startGeneration(t, server+tt.before+proxyRoutes)
			data := server + tt.after + proxyRoutes
			if tt.name == "address" {
				data = strings.Replace(data, ":8080", ":8081", 1)
			}
			next, err := prepareFromFile(current, reloadFile(t, data))
			if next != nil || err == nil || err.Error() != "restart required for "+tt.fields {
				t.Fatalf("candidate %v, error %v, want restart for %s", next, err, tt.fields)
			}
		})
	}
}

func TestPrepareReloadIsolation(t *testing.T) {
	const server = "server:\n  address: ':8080'\n  metrics: {}\n  rate_limit: {requests_per_second: 1, burst: 1}\n"
	current := startGeneration(t, server+proxyRoutes)
	scrape := func() string {
		w := httptest.NewRecorder()
		promhttp.HandlerFor(current.collector.Registry, promhttp.HandlerOpts{}).ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		if w.Code != http.StatusOK {
			t.Fatal(w.Body.String())
		}
		return w.Body.String()
	}
	before := scrape()
	for _, tt := range []struct{ name, data, reason string }{
		{"missing", "", "cannot open"},
		{"syntax", "private: [", "invalid YAML"},
		{"unknown", "private: true", "invalid YAML"},
		{"extra document", server + proxyRoutes + "---\nprivate: true", "exactly one"},
		{"timeout", server + "  idle_timeout: private\n" + proxyRoutes, "invalid configuration settings"},
		{"upstream", server + strings.Replace(proxyRoutes, "localhost", "private:secret@localhost", 1), "invalid configuration settings"},
		{"root", server + "routes: [{path: /files/, root: /private/missing-gorpx-root}]", "invalid configuration settings"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "private")
			if tt.data != "" {
				path = reloadFile(t, tt.data)
			}
			candidate, err := prepareFromFile(current, path)
			if candidate != nil || err == nil || !strings.Contains(err.Error(), tt.reason) || strings.Contains(err.Error(), "private") {
				t.Fatalf("candidate %v, unexpected diagnostic %v", candidate, err)
			}
		})
	}
	data := server + "  idle_timeout: 1m\n  read_header_timeout: 5000ms\n  max_header_bytes: 16384\n  max_body_bytes: 2\n" + strings.Replace(proxyRoutes, "/api/", "/new/", 1)
	data = strings.Replace(data, "burst: 1", "burst: 1, max_clients: 10000", 1)
	candidate, err := prepareFromFile(current, reloadFile(t, data))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(candidate.CloseIdleConnections)
	if current.collector != candidate.collector || current.limiter == nil || current.limiter != candidate.limiter {
		t.Fatal("unchanged metrics and limiter must be shared")
	}
	if before != scrape() {
		t.Fatal("preparation changed live metrics")
	}
	candidate.activateMetrics()
	after := scrape()
	if strings.Contains(after, `gorpx_upstream_healthy{route="/api/"`) || !strings.Contains(after, `gorpx_upstream_healthy{route="/new/"`) {
		t.Fatalf("unexpected health gauges: %s", after)
	}
	for _, tc := range []struct {
		g    *generation
		want int
	}{{candidate, 413}, {current, 404}} {
		w := httptest.NewRecorder()
		tc.g.ServeHTTP(w, httptest.NewRequest("POST", "/missing", strings.NewReader("abc")))
		if w.Code != tc.want {
			t.Fatalf("status %d, want %d", w.Code, tc.want)
		}
	}
}

func TestPrepareReloadRateLimit(t *testing.T) {
	yaml := func(policy string) string {
		return "server:\n  address: ':8080'\n  " + policy + proxyRoutes
	}
	const policy = "rate_limit: {requests_per_second: 1, burst: 1, max_clients: 2}"
	current := startGeneration(t, yaml(policy))
	for _, change := range []string{"requests_per_second: 1", "burst: 1", "max_clients: 2"} {
		next, err := prepareFromFile(current, reloadFile(t, yaml(strings.Replace(policy, change, change+"0", 1))))
		if err != nil {
			t.Fatal(err)
		}
		if next.limiter == nil || next.limiter == current.limiter {
			t.Fatalf("reused limiter after changing %s", change)
		}
	}
	disabled, err := prepareFromFile(current, reloadFile(t, yaml("")))
	if err != nil || disabled.limiter != nil {
		t.Fatalf("disable limiter: %v", err)
	}
	enabled, err := prepareFromFile(disabled, reloadFile(t, yaml(policy)))
	if err != nil || enabled.limiter == nil || enabled.limiter == current.limiter {
		t.Fatalf("enable limiter: %v", err)
	}
	same, err := prepareFromFile(current, reloadFile(t, yaml(policy)))
	if err != nil {
		t.Fatal(err)
	}
	// Freeze refill time across dispatches. Unmatched paths still pass
	// through the limiter and require no network I/O.
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			g    *generation
			want int
		}{{current, 404}, {same, 429}, {enabled, 404}} {
			w := httptest.NewRecorder()
			tc.g.ServeHTTP(w, httptest.NewRequest("GET", "/missing", nil))
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
		}
	})
}
