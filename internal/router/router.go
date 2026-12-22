package router

import (
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/middleware"
	"github.com/alirezagholamii/gorpx/internal/proxy"
	"github.com/alirezagholamii/gorpx/internal/static"
)

func NewWithHealth(
	routes []config.Route,
) (http.Handler, []proxy.HealthRunner, error) {
	return NewWithHealthMetrics(routes, nil)
}

func NewWithHealthMetrics(
	routes []config.Route,
	trackUpstreams func(route string, count int) func(index int, healthy bool),
) (http.Handler, []proxy.HealthRunner, error) {
	built, err := Build(routes, trackUpstreams)
	if err != nil {
		return nil, nil, err
	}
	return built, built.Runners, nil
}

// Router groups the configured routes and their lifecycle resources.
type Router struct {
	http.Handler
	Runners []proxy.HealthRunner
	proxies []*proxy.Handler
}

func (r *Router) CloseIdleConnections() {
	for _, h := range r.proxies {
		h.CloseIdleConnections()
	}
}

func Build(
	routes []config.Route,
	trackUpstreams func(route string, count int) func(index int, healthy bool),
) (*Router, error) {
	mux := http.NewServeMux()
	built := &Router{Handler: mux}
	// Construction is passive. No connections or workers exist until
	// the returned handler or runners are used.
	seen := make(map[string]bool)

	for _, route := range routes {
		if err := config.ValidateRoutePath(route.Path); err != nil {
			return nil, err
		}

		if seen[route.Path] {
			return nil, fmt.Errorf("duplicate route: %q", route.Path)
		}
		seen[route.Path] = true

		hasUpstreams := len(route.Upstreams) > 0
		hasRoot := route.Root != ""

		if hasUpstreams == hasRoot {
			return nil, fmt.Errorf(
				"route %q must define exactly one of upstreams or root",
				route.Path,
			)
		}

		if err := config.ValidateRouteHealthCheck(route); err != nil {
			return nil, err
		}

		if hasRoot {
			if route.ResponseHeaderTimeout != "" {
				return nil, fmt.Errorf(
					"route %q: response_header_timeout is only valid for upstream routes",
					route.Path,
				)
			}

			mux.Handle(route.Path, middleware.WithMetricRoute(route.Path, static.New(route.Path, route.Root)))
			continue
		}

		targets := make([]*url.URL, 0, len(route.Upstreams))

		for i, upstream := range route.Upstreams {
			target, err := config.ParseUpstreamURL(upstream)
			if err != nil {
				return nil, fmt.Errorf(
					"route %q: invalid upstream #%d: %w",
					route.Path,
					i+1,
					err,
				)
			}

			targets = append(targets, target)
		}

		responseHeaderTimeout := 15 * time.Second

		if route.ResponseHeaderTimeout != "" {
			parsed, err := time.ParseDuration(route.ResponseHeaderTimeout)
			if err != nil {
				return nil, fmt.Errorf(
					"route %q: parse response header timeout: %w",
					route.Path,
					err,
				)
			}

			if parsed <= 0 {
				return nil, fmt.Errorf(
					"route %q: response header timeout must be positive",
					route.Path,
				)
			}

			responseHeaderTimeout = parsed
		}

		var observe func(index int, healthy bool)
		if route.HealthCheck != nil && trackUpstreams != nil {
			observe = trackUpstreams(route.Path, len(targets))
		}
		handler, runner, err := proxy.Build(
			targets,
			responseHeaderTimeout,
			route.HealthCheck,
			observe,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"route %q: create proxy: %w",
				route.Path,
				err,
			)
		}

		built.proxies = append(built.proxies, handler)
		mux.Handle(route.Path, middleware.WithMetricRoute(route.Path, handler))

		if runner != nil {
			built.Runners = append(built.Runners, runner)
		}
	}

	return built, nil
}

func New(routes []config.Route) (http.Handler, error) {
	for _, route := range routes {
		if route.HealthCheck != nil {
			return nil, fmt.Errorf("route %q: health_check requires router.NewWithHealth()", route.Path)
		}
	}

	handler, _, err := NewWithHealth(routes)
	return handler, err
}
