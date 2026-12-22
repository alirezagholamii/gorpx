package metrics

import (
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
)

type Metrics struct {
	Registry *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inFlight prometheus.Gauge
	healthy  healthCollector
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
		checks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gorpx_upstream_health_checks_total",
			Help: "Number of completed active upstream health checks by outcome.",
		}, []string{"route", "upstream", "outcome"}),
	}
	m.healthy.current.Store(newGauges())
	m.Registry.MustRegister(m.requests, m.duration, m.inFlight, &m.healthy, m.checks)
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

// A scrape sees a complete set of gauges even while the active routes change.
type healthCollector struct {
	current atomic.Pointer[prometheus.GaugeVec]
}

func (c *healthCollector) Describe(ch chan<- *prometheus.Desc) {
	c.current.Load().Describe(ch)
}

func (c *healthCollector) Collect(ch chan<- prometheus.Metric) {
	c.current.Load().Collect(ch)
}

func newGauges() *prometheus.GaugeVec {
	return prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gorpx_upstream_healthy",
		Help: "Whether active health checks consider an upstream eligible for routing.",
	}, []string{"route", "upstream"})
}

// ProbeBindings owns private health gauges and defers shared counter
// initialization until the generation is accepted.
type ProbeBindings struct {
	gauges  *prometheus.GaugeVec
	pending []func(*Metrics)
}

func (b *ProbeBindings) Prepare(route string, count int) func(index int, healthy bool) {
	if b.gauges == nil {
		b.gauges = newGauges()
	}
	series := make([]struct {
		gauge            prometheus.Gauge
		success, failure prometheus.Counter
	}, count)
	route = routeLabel(route)
	for i := range series {
		upstream := strconv.Itoa(i + 1)
		series[i].gauge = b.gauges.WithLabelValues(route, upstream)
		series[i].gauge.Set(1)
		b.pending = append(b.pending, func(m *Metrics) {
			series[i].success = m.checks.WithLabelValues(route, upstream, "success")
			series[i].failure = m.checks.WithLabelValues(route, upstream, "failure")
		})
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

// Activate runs once before starting the associated probe goroutines.
// Late observations retain their old gauges and share cumulative counters.
func (b *ProbeBindings) Activate(m *Metrics) {
	for _, bind := range b.pending {
		bind(m)
	}
	b.pending = nil
	if b.gauges == nil {
		b.gauges = newGauges()
	}
	m.healthy.current.Store(b.gauges)
}

// RegisterReloads installs process-wide reload metrics once at runtime startup.
// The returned recorder accepts completed attempts only.
func (m *Metrics) RegisterReloads() func(bool) {
	attempts := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "gorpx_config_reloads_total",
		Help: "Number of completed configuration reload attempts by result.",
	}, []string{"result"})
	last := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "gorpx_config_last_reload_success_timestamp_seconds",
		Help: "Unix timestamp of the last successful configuration reload, or zero before the first success.",
	})
	success := attempts.WithLabelValues("success")
	failure := attempts.WithLabelValues("failure")
	m.Registry.MustRegister(attempts, last)
	return func(activated bool) {
		if activated {
			last.SetToCurrentTime()
			success.Inc()
		} else {
			failure.Inc()
		}
	}
}
