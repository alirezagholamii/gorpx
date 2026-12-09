package server

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/metrics"
)

func TestHTTPMetrics(t *testing.T) {
	staticRoot := t.TempDir()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(backend.Close)
	cfg := config.Config{
		Server: config.Server{
			Address:      "127.0.0.1:8080",
			Metrics:      &config.Metrics{},
			RateLimit:    &config.RateLimit{RequestsPerSecond: 1, Burst: 1},
			MaxBodyBytes: 3,
		},
		Routes: []config.Route{
			{Path: "/api/", Upstreams: []string{backend.URL}},
			{Path: "/static/", Root: staticRoot},
			{Path: "/\xff/", Root: staticRoot},
		},
	}
	srv, _, collector, err := newApplication(config.ApplyDefaults(cfg))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		method, path, body, peer string
		want                     int
	}{
		{http.MethodGet, "/", "", "192.0.2.1:1", http.StatusOK},
		{http.MethodHead, "/health", "", "192.0.2.1:2", http.StatusOK},
		{http.MethodPost, "/api/items", "oversize", "192.0.2.1:3", http.StatusRequestEntityTooLarge},
		{http.MethodGet, "/api/items/123?secret=value", "", "192.0.2.3:1", http.StatusNoContent},
		{http.MethodGet, "/api/items/456", "", "192.0.2.4:1", http.StatusNoContent},
		{http.MethodGet, "/api/items/789", "", "192.0.2.4:2", http.StatusTooManyRequests},
		{http.MethodGet, "/static/missing", "", "192.0.2.5:1", http.StatusNotFound},
		{"CUSTOM", "/missing", "", "192.0.2.6:1", http.StatusNotFound},
		{http.MethodGet, "/api", "", "192.0.2.7:1", http.StatusTemporaryRedirect},
		{http.MethodGet, "/%FF/missing", "", "192.0.2.8:1", http.StatusNotFound},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		req.RemoteAddr = tt.peer
		req.Header.Set("X-Request-ID", "untrusted")
		resp := httptest.NewRecorder()
		srv.Handler.ServeHTTP(resp, req)
		if resp.Code != tt.want {
			t.Fatalf("%s %s status = %d, want %d", tt.method, tt.path, resp.Code, tt.want)
		}
		if id := resp.Header().Get("X-Request-ID"); id == "" || id == "untrusted" {
			t.Fatalf("invalid request ID for %s: %q", tt.path, id)
		}
	}

	families, err := collector.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 3 {
		t.Fatalf("metric families = %d, want 3", len(families))
	}
	counters := make(map[string]float64)
	durations := make(map[string]uint64)
	for _, family := range families {
		for _, sample := range family.GetMetric() {
			labels := make(map[string]string)
			for _, label := range sample.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			switch family.GetName() {
			case "gorpx_http_requests_total":
				if len(labels) != 3 {
					t.Fatalf("counter labels = %v, want route, method and status", labels)
				}
				key := fmt.Sprintf("%s %s %s", labels["method"], labels["route"], labels["status"])
				counters[key] = sample.GetCounter().GetValue()
			case "gorpx_http_request_duration_seconds":
				if len(labels) != 1 || labels["route"] == "" {
					t.Fatalf("histogram labels = %v, want route", labels)
				}
				durations[labels["route"]] = sample.GetHistogram().GetSampleCount()
			case "gorpx_http_requests_in_flight":
				if len(labels) != 0 || sample.GetGauge().GetValue() != 0 {
					t.Fatalf("in-flight sample = %v, want 0 without labels", sample)
				}
			default:
				t.Fatalf("unexpected metric family %s", family.GetName())
			}
		}
	}
	wantCounters := map[string]float64{
		"GET greeting 200":   1,
		"HEAD health 200":    1,
		"POST unrouted 413":  1,
		"GET /api/ 204":      2,
		"GET unrouted 429":   1,
		"GET /static/ 404":   1,
		"OTHER unrouted 404": 1,
		"GET unrouted 307":   1,
		"GET /%FF/ 404":      1,
	}
	if !maps.Equal(counters, wantCounters) {
		t.Errorf("counters = %v, want %v", counters, wantCounters)
	}
	wantDurations := map[string]uint64{"greeting": 1, "health": 1, "unrouted": 4, "/api/": 2, "/static/": 1, "/%FF/": 1}
	if !maps.Equal(durations, wantDurations) {
		t.Errorf("histogram sample counts = %v, want %v", durations, wantDurations)
	}

	_, _, second, err := newApplication(config.ApplyDefaults(cfg))
	if err != nil {
		t.Fatal(err)
	}
	initial, err := second.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(initial) != 1 || initial[0].GetName() != "gorpx_http_requests_in_flight" {
		t.Fatalf("second server collectors contain observations: %v", initial)
	}
	cfg.Server.Metrics = nil
	if _, _, disabled, err := newApplication(config.ApplyDefaults(cfg)); err != nil || disabled != nil {
		t.Fatalf("disabled collector = %v, error = %v", disabled, err)
	}
}

func TestHTTPMetricsDuringStream(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: first\n\n")
		http.NewResponseController(w).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(backend.Close)
	srv, _, collector, err := newApplication(config.ApplyDefaults(config.Config{
		Server: config.Server{Address: "127.0.0.1:8080", Metrics: &config.Metrics{}},
		Routes: []config.Route{{Path: "/api/", Upstreams: []string{backend.URL}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	// Closing done after the handler returns also waits for metric observation.
	done := make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		srv.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(app.Close)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, app.URL+"/api/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := app.Client()
	client.Timeout = testMetricsWait
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var first [13]byte
	if _, err := io.ReadFull(resp.Body, first[:]); err != nil || string(first[:]) != "data: first\n\n" {
		t.Fatalf("first event = %q, error = %v", first, err)
	}
	if got := metricInFlight(t, collector); got != 1 {
		t.Errorf("in-flight while streaming = %v, want 1", got)
	}
	close(release)
	select {
	case <-done:
	case <-req.Context().Done():
		t.Fatal(req.Context().Err())
	case <-time.After(testMetricsWait):
		t.Fatal("stream did not finish")
	}
	if got := metricInFlight(t, collector); got != 0 {
		t.Errorf("in-flight after stream = %v, want 0", got)
	}
}

const testMetricsWait = 5 * time.Second

func metricInFlight(t *testing.T, collector *metrics.Metrics) float64 {
	t.Helper()
	families, err := collector.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == "gorpx_http_requests_in_flight" {
			return family.GetMetric()[0].GetGauge().GetValue()
		}
	}
	t.Fatal("missing in-flight gauge")
	return 0
}
