package metrics

import (
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
)

type Metrics struct {
	Registry *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inFlight prometheus.Gauge
	healthy  *prometheus.GaugeVec
	checks   *prometheus.CounterVec
}

func New() *Metrics {
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gorpx_http_requests_total",
			Help: "Number of application requests whose handler returned normally.",
		}, []string{"route", "method", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gorpx_http_request_duration_seconds",
			Help:    "Time in seconds until the application handler returned normally.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15, 30, 60},
		}, []string{"route"}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gorpx_http_requests_in_flight",
			Help: "Number of application requests currently being handled.",
		}),
		healthy: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "gorpx_upstream_healthy",
			Help: "Whether active health checks consider an upstream eligible for routing.",
		}, []string{"route", "upstream"}),
		checks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gorpx_upstream_health_checks_total",
			Help: "Number of completed active upstream health checks by outcome.",
		}, []string{"route", "upstream", "outcome"}),
	}
	m.Registry.MustRegister(m.requests, m.duration, m.inFlight, m.healthy, m.checks)
	return m
}

func (m *Metrics) RequestStarted() {
	m.inFlight.Inc()
}

func (m *Metrics) RequestFinished() {
	m.inFlight.Dec()
}

func (m *Metrics) ObserveRequest(route, method, status string, duration time.Duration) {
	route = routeLabel(route)
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
	default:
		method = "OTHER"
	}
	m.requests.WithLabelValues(route, method, status).Inc()
	m.duration.WithLabelValues(route).Observe(duration.Seconds())
}

// TrackUpstreams initializes the series for a route with active probes and
// returns a recorder indexed by the scheduler's zero-based upstream position.
func (m *Metrics) TrackUpstreams(route string, count int) func(index int, healthy bool) {
	series := make([]struct {
		gauge            prometheus.Gauge
		success, failure prometheus.Counter
	}, count)
	route = routeLabel(route)
	for i := range series {
		upstream := strconv.Itoa(i + 1)
		series[i].gauge = m.healthy.WithLabelValues(route, upstream)
		series[i].gauge.Set(1)
		series[i].success = m.checks.WithLabelValues(route, upstream, "success")
		series[i].failure = m.checks.WithLabelValues(route, upstream, "failure")
	}
	return func(index int, healthy bool) {
		sample := series[index]
		if healthy {
			sample.gauge.Set(1)
			sample.success.Inc()
			return
		}
		sample.gauge.Set(0)
		sample.failure.Inc()
	}
}

func routeLabel(route string) string {
	if utf8.ValidString(route) {
		return route
	}
	// Route configuration permits non-UTF-8 bytes but forbids literal percent escapes.
	return (&url.URL{Path: route}).EscapedPath()
}
