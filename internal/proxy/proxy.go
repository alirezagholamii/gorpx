package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

type selectedUpstream struct {
	target *url.URL
}

type selectedUpstreamKey struct{}

func New(targets []*url.URL, responseHeaderTimeout time.Duration) http.Handler {
	selector := newRoundRobin(targets)
	return newHandler(selector, responseHeaderTimeout)
}

// Handler owns the transport used to forward requests for one route.
type Handler struct {
	http.Handler
	transport *http.Transport
}

func (h *Handler) CloseIdleConnections() {
	h.transport.CloseIdleConnections()
}

func newHandler(
	selector *roundRobin,
	responseHeaderTimeout time.Duration,
) *Handler {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = responseHeaderTimeout

	reverseProxy := &httputil.ReverseProxy{
		Transport: transport,

		Rewrite: func(pr *httputil.ProxyRequest) {
			selected := pr.In.Context().Value(selectedUpstreamKey{}).(*selectedUpstream)

			pr.SetURL(selected.target)
			pr.SetXForwarded()

			// Preserve Gorpx's trusted request ID.
			if requestID := pr.In.Header.Get("X-Request-ID"); requestID != "" {
				pr.Out.Header.Set("X-Request-ID", requestID)
			}
		},

		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			selected := r.Context().Value(selectedUpstreamKey{}).(*selectedUpstream)

			slog.Error(
				"upstream request failed",
				"upstream", selected.target.Host,
				"path", r.URL.Path,
				"request_id", r.Header.Get("X-Request-ID"),
				"error", err,
			)

			http.Error(w, "Bad Gateway", http.StatusBadGateway)
		},
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, ok := selector.Next()
		if !ok {
			http.Error(
				w,
				"Service Unavailable",
				http.StatusServiceUnavailable,
			)
			return
		}

		selected := &selectedUpstream{
			target: target,
		}

		ctx := context.WithValue(
			r.Context(),
			selectedUpstreamKey{},
			selected,
		)

		reverseProxy.ServeHTTP(w, r.WithContext(ctx))
	})
	return &Handler{Handler: handler, transport: transport}
}

func NewWithHealth(
	targets []*url.URL,
	responseHeaderTimeout time.Duration,
	hc *config.HealthCheck,
) (http.Handler, HealthRunner, error) {
	return NewWithHealthObserver(targets, responseHeaderTimeout, hc, nil)
}

// NewWithHealthObserver reports each completed probe using zero-based indices.
func NewWithHealthObserver(
	targets []*url.URL,
	responseHeaderTimeout time.Duration,
	hc *config.HealthCheck,
	observe func(index int, healthy bool),
) (http.Handler, HealthRunner, error) {
	handler, runner, err := Build(targets, responseHeaderTimeout, hc, observe)
	if err != nil {
		return nil, nil, err
	}
	return handler, runner, nil
}

// Build prepares a proxy and optional runner without starting probes.
func Build(
	targets []*url.URL,
	responseHeaderTimeout time.Duration,
	hc *config.HealthCheck,
	observe func(index int, healthy bool),
) (*Handler, HealthRunner, error) {
	selector := newRoundRobin(targets)

	if hc == nil {
		return newHandler(selector, responseHeaderTimeout), nil, nil
	}

	interval, err := time.ParseDuration(hc.Interval)
	if err != nil || interval <= 0 {
		return nil, nil, fmt.Errorf(
			"invalid health check interval %q",
			hc.Interval,
		)
	}

	timeout, err := time.ParseDuration(hc.Timeout)
	if err != nil || timeout <= 0 {
		return nil, nil, fmt.Errorf(
			"invalid health check timeout %q",
			hc.Timeout,
		)
	}

	if timeout > interval {
		return nil, nil, fmt.Errorf(
			"health check timeout must not exceed interval",
		)
	}

	scheduler := newHealthScheduler(
		selector,
		hc.Path,
		interval,
		timeout,
	)
	scheduler.observe = observe

	return newHandler(selector, responseHeaderTimeout), scheduler, nil
}
