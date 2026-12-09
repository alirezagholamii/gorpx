package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

func TestIntegrationUpstreamMetrics(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	probeStarted := make(chan struct{})
	probeStatus := make(chan int)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case probeStarted <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		select {
		case status := <-probeStatus:
			w.WriteHeader(status)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(backend.Close)
	app, management, runners, err := NewWithManagement(config.Config{
		Server: config.Server{Address: "127.0.0.1:8080", Metrics: &config.Metrics{}},
		Routes: []config.Route{
			{
				Path: "/api/", Upstreams: []string{backend.URL},
				HealthCheck: &config.HealthCheck{Path: "/health", Interval: "500ms", Timeout: "500ms"},
			},
			{Path: "/unchecked/", Upstreams: []string{backend.URL}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(runners) != 1 {
		t.Fatalf("health runners = %d, want 1", len(runners))
	}
	managementHTTP := httptest.NewServer(management.Handler)
	t.Cleanup(managementHTTP.Close)
	client := managementHTTP.Client()
	client.Timeout = time.Second
	assertMetrics := func(healthy, success, failure int) string {
		t.Helper()
		resp, err := client.Get(managementHTTP.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("scrape status = %d, error = %v", resp.StatusCode, err)
		}
		body := string(data)
		for _, sample := range []string{
			fmt.Sprintf(`gorpx_upstream_healthy{route="/api/",upstream="1"} %d`, healthy),
			fmt.Sprintf(`gorpx_upstream_health_checks_total{outcome="success",route="/api/",upstream="1"} %d`, success),
			fmt.Sprintf(`gorpx_upstream_health_checks_total{outcome="failure",route="/api/",upstream="1"} %d`, failure),
		} {
			if !strings.Contains(body, sample+"\n") {
				t.Fatalf("scrape missing %q\n%s", sample, body)
			}
		}
		if strings.Contains(body, backend.URL) || strings.Contains(body, "/unchecked/") {
			t.Fatalf("scrape includes backend URL or unchecked upstream:\n%s", body)
		}
		return body
	}
	assertRouteStatus := func(want int) {
		t.Helper()
		response := httptest.NewRecorder()
		app.Handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/items", nil))
		if response.Code != want {
			t.Fatalf("/api/items status = %d, want %d", response.Code, want)
		}
	}
	awaitProbe := func() {
		t.Helper()
		select {
		case <-probeStarted:
		case <-ctx.Done():
			t.Fatal("probe did not reach upstream")
		}
	}
	respond := func(status int) {
		t.Helper()
		select {
		case probeStatus <- status:
		case <-ctx.Done():
			t.Fatal("probe did not accept a response")
		}
	}

	assertMetrics(1, 0, 0)
	probeCtx, stopProbes := context.WithCancel(ctx)
	stopped := make(chan struct{})
	t.Cleanup(func() {
		stopProbes()
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Error("health runner did not stop during cleanup")
		}
	})
	go func() {
		defer close(stopped)
		runners[0].Run(probeCtx)
	}()
	awaitProbe()
	respond(http.StatusServiceUnavailable)
	awaitProbe()
	if scrape := assertMetrics(0, 0, 1); strings.Contains(scrape, "gorpx_http_requests_total") {
		t.Fatal("active health probes were counted as application requests")
	}
	assertRouteStatus(http.StatusServiceUnavailable)
	respond(http.StatusServiceUnavailable)
	awaitProbe()
	assertMetrics(0, 0, 2)

	// Leave this probe unanswered so its own timeout records a failure.
	awaitProbe()
	assertMetrics(0, 0, 3)
	respond(http.StatusOK)
	awaitProbe()
	assertMetrics(1, 1, 3)
	assertRouteStatus(http.StatusNoContent)

	// Stop an active probe and check the previous result remains in the scrape.
	stopProbes()
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("health runner did not stop")
	}
	assertMetrics(1, 1, 3)
}

func TestUpstreamMetricsUseConfiguredPositions(t *testing.T) {
	const target = "http://127.0.0.1:1234"
	_, management, _, err := NewWithManagement(config.Config{
		Server: config.Server{Address: "127.0.0.1:8080", Metrics: &config.Metrics{}},
		Routes: []config.Route{{Path: "/api/", Upstreams: []string{target, target}, HealthCheck: &config.HealthCheck{}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	management.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("scrape status = %d, want 200", response.Code)
	}
	for _, position := range []string{"1", "2"} {
		sample := fmt.Sprintf("gorpx_upstream_healthy{route=\"/api/\",upstream=%q} 1\n", position)
		if !strings.Contains(response.Body.String(), sample) {
			t.Errorf("scrape missing %q", sample)
		}
	}
}
