package server

import (
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alirezagholamii/gorpx/internal/config"
)

func TestManagementMetrics(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "metrics"), []byte("application route"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Server: config.Server{
			Address:   "127.0.0.1:8080",
			RateLimit: &config.RateLimit{RequestsPerSecond: 1, Burst: 1},
		},
		Routes: []config.Route{{Path: "/", Root: root}},
	}
	if _, management, _, err := NewWithManagement(cfg); err != nil || management != nil {
		t.Fatalf("disabled management = %v, error = %v", management, err)
	}
	cfg.Server.Metrics = &config.Metrics{}
	app, management, _, err := NewWithManagement(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if management == nil || management.Addr != "127.0.0.1:9090" {
		t.Fatalf("management server = %v, want default address 127.0.0.1:9090", management)
	}
	managementHTTP := httptest.NewUnstartedServer(management.Handler)
	managementHTTP.Config = management
	managementHTTP.Start()
	t.Cleanup(managementHTTP.Close)
	client := managementHTTP.Client()
	client.Timeout = testMetricsWait

	scrape := func() string {
		t.Helper()
		resp, err := client.Get(managementHTTP.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		contentType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if resp.StatusCode != http.StatusOK || err != nil || contentType != "text/plain" || params["version"] != "0.0.4" {
			t.Fatalf("scrape status = %d, content type = %q", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		if id := resp.Header.Get("X-Request-ID"); id != "" {
			t.Errorf("scrape request ID = %q, want absent", id)
		}
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	before := scrape()
	if !strings.Contains(before, "gorpx_http_requests_in_flight 0\n") || strings.Contains(before, "gorpx_http_requests_total") {
		t.Fatalf("initial scrape = %q, want idle gauge and no application requests", before)
	}

	// The application's /metrics path retains its configured static handler and rate limit.
	request := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = "127.0.0.1:1000"
		resp := httptest.NewRecorder()
		app.Handler.ServeHTTP(resp, req)
		return resp
	}
	if resp := request(); resp.Code != http.StatusOK || resp.Body.String() != "application route" {
		t.Fatalf("application response = %d %q", resp.Code, resp.Body.String())
	}
	if resp := request(); resp.Code != http.StatusTooManyRequests {
		t.Fatalf("second application response = %d, want 429", resp.Code)
	}
	after := scrape()
	for _, sample := range []string{
		`gorpx_http_requests_total{method="GET",route="/",status="200"} 1`,
		`gorpx_http_requests_total{method="GET",route="unrouted",status="429"} 1`,
		`gorpx_http_request_duration_seconds_count{route="/"} 1`,
	} {
		if !strings.Contains(after, sample+"\n") {
			t.Errorf("scrape missing %q", sample)
		}
	}
	if repeated := scrape(); repeated != after {
		t.Error("scrapes changed application metrics")
	}

	options, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, managementHTTP.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	options.URL.Opaque = "*"
	response, err := client.Do(options)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Errorf("OPTIONS * status = %d, want 404", response.StatusCode)
	}
}

func TestManagementMetricsRouting(t *testing.T) {
	_, management, _, err := NewWithManagement(config.Config{
		Server: config.Server{Address: "127.0.0.1:8080", Metrics: &config.Metrics{Address: "[::1]:9191"}},
		Routes: []config.Route{{Path: "/", Root: t.TempDir()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if management.Addr != "[::1]:9191" {
		t.Fatalf("management address = %q, want [::1]:9191", management.Addr)
	}
	for _, tt := range []struct {
		name, method, path string
		status             int
		allow              string
	}{
		{"post", http.MethodPost, "/metrics", http.StatusMethodNotAllowed, http.MethodGet},
		{"head", http.MethodHead, "/metrics", http.StatusMethodNotAllowed, http.MethodGet},
		{"subtree", http.MethodGet, "/metrics/extra", http.StatusNotFound, ""},
		{"trailing slash", http.MethodGet, "/metrics/", http.StatusNotFound, ""},
		{"escaped path", http.MethodGet, "/met%72ics", http.StatusNotFound, ""},
		{"noncanonical", http.MethodGet, "/extra/../metrics", http.StatusNotFound, ""},
		{"application health", http.MethodGet, "/health", http.StatusNotFound, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			resp := httptest.NewRecorder()
			management.Handler.ServeHTTP(resp, req)
			if resp.Code != tt.status || resp.Header().Get("Allow") != tt.allow {
				t.Errorf("status = %d, Allow = %q, want %d and %q", resp.Code, resp.Header().Get("Allow"), tt.status, tt.allow)
			}
		})
	}
}
