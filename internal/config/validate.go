package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func Validate(cfg Config) error {
	_, port, err := net.SplitHostPort(cfg.Server.Address)
	if err != nil {
		return fmt.Errorf("invalid server address: %w", err)
	}

	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return fmt.Errorf("invalid server port: %q", port)
	}

	timeouts := []struct {
		name  string
		value string
	}{
		{"read_header_timeout", cfg.Server.ReadHeaderTimeout},
		{"body_read_timeout", cfg.Server.BodyReadTimeout},
		{"idle_timeout", cfg.Server.IdleTimeout},
	}

	for _, timeout := range timeouts {
		if timeout.value == "" {
			continue
		}

		duration, err := time.ParseDuration(timeout.value)
		if err != nil {
			return fmt.Errorf(
				"invalid %s %q: %w",
				timeout.name,
				timeout.value,
				err,
			)
		}

		if duration <= 0 {
			return fmt.Errorf(
				"%s must be greater than zero",
				timeout.name,
			)
		}
	}

	if cfg.Server.MaxHeaderBytes < 0 {
		return fmt.Errorf(
			"max_header_bytes must not be negative: %d",
			cfg.Server.MaxHeaderBytes,
		)
	}

	if cfg.Server.MaxBodyBytes < 0 {
		return fmt.Errorf(
			"max_body_bytes must not be negative: %d",
			cfg.Server.MaxBodyBytes,
		)
	}

	if limit := cfg.Server.RateLimit; limit != nil {
		if limit.RequestsPerSecond <= 0 {
			return fmt.Errorf("server.rate_limit.requests_per_second must be greater than zero")
		}
		// The limiter represents each token in billionths.
		const maxBurst = math.MaxInt64 / int64(time.Second)
		if limit.Burst <= 0 || int64(limit.Burst) > maxBurst {
			return fmt.Errorf("server.rate_limit.burst %d is outside the range 1 to %d", limit.Burst, maxBurst)
		}
		if limit.MaxClients != nil && *limit.MaxClients <= 0 {
			return fmt.Errorf("server.rate_limit.max_clients must be greater than zero")
		}
	}

	if metrics := cfg.Server.Metrics; metrics != nil {
		if err := validateMetricsAddress(metrics.Address); err != nil {
			return err
		}
	}

	if len(cfg.Routes) == 0 {
		return fmt.Errorf("at least one route is required")
	}

	seen := make(map[string]bool)

	for _, route := range cfg.Routes {
		if err := ValidateRoutePath(route.Path); err != nil {
			return err
		}

		if seen[route.Path] {
			return fmt.Errorf("duplicate route: %q", route.Path)
		}
		seen[route.Path] = true

		if route.Upstreams != nil && len(route.Upstreams) == 0 {
			return fmt.Errorf(
				"route %q: upstreams must not be empty",
				route.Path,
			)
		}

		hasUpstreams := len(route.Upstreams) > 0
		hasRoot := route.Root != ""

		if hasUpstreams == hasRoot {
			return fmt.Errorf(
				"route %q must define exactly one of upstreams or root",
				route.Path,
			)
		}

		if hasRoot && route.ResponseHeaderTimeout != "" {
			return fmt.Errorf(
				"route %q: response_header_timeout is only valid for upstream routes",
				route.Path,
			)
		}

		if route.ResponseHeaderTimeout != "" {
			duration, err := time.ParseDuration(route.ResponseHeaderTimeout)
			if err != nil {
				return fmt.Errorf(
					"route %q: invalid response_header_timeout %q: %w",
					route.Path,
					route.ResponseHeaderTimeout,
					err,
				)
			}

			if duration <= 0 {
				return fmt.Errorf(
					"route %q: response_header_timeout must be greater than zero",
					route.Path,
				)
			}
		}

		if hasRoot {
			info, err := os.Stat(route.Root)
			if err != nil {
				return fmt.Errorf(
					"route %q: invalid static root %q: %w",
					route.Path,
					route.Root,
					err,
				)
			}

			if !info.IsDir() {
				return fmt.Errorf(
					"route %q: static root %q is not a directory",
					route.Path,
					route.Root,
				)
			}
		}

		for i, upstream := range route.Upstreams {
			if _, err := ParseUpstreamURL(upstream); err != nil {
				return fmt.Errorf(
					"route %q: invalid upstream #%d: %w",
					route.Path,
					i+1,
					err,
				)
			}
		}

		if err := ValidateRouteHealthCheck(route); err != nil {
			return err
		}
	}

	return nil
}

func validateMetricsAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("server.metrics.address must be an IP address and port: %w", err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return errors.New("server.metrics.address must use a numeric loopback IP")
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return errors.New("server.metrics.address port must be between 1 and 65535")
	}
	return nil
}

// ValidateRouteHealthCheck validates health-check settings after defaults are applied.
func ValidateRouteHealthCheck(route Route) error {
	hc := route.HealthCheck
	if hc == nil {
		return nil
	}

	if route.Root != "" {
		return fmt.Errorf(
			"route %q: health_check is only valid for upstream routes",
			route.Path,
		)
	}

	if !strings.HasPrefix(hc.Path, "/") ||
		strings.HasPrefix(hc.Path, "//") ||
		strings.ContainsAny(hc.Path, "?#{}%\\ \t\r\n") {
		return fmt.Errorf(
			"route %q: invalid health check path %q",
			route.Path,
			hc.Path,
		)
	}

	for _, segment := range strings.Split(hc.Path, "/") {
		if segment == "." || segment == ".." {
			return fmt.Errorf(
				"route %q: invalid health check path %q",
				route.Path,
				hc.Path,
			)
		}
	}

	interval, err := time.ParseDuration(hc.Interval)
	if err != nil || interval <= 0 {
		return fmt.Errorf(
			"route %q: invalid health check interval %q",
			route.Path,
			hc.Interval,
		)
	}

	timeout, err := time.ParseDuration(hc.Timeout)
	if err != nil || timeout <= 0 {
		return fmt.Errorf(
			"route %q: invalid health check timeout %q",
			route.Path,
			hc.Timeout,
		)
	}

	if timeout > interval {
		return fmt.Errorf(
			"route %q: health check timeout must not exceed interval",
			route.Path,
		)
	}

	return nil
}

// ParseUpstreamURL parses and validates an upstream URL for config and routing.
// Its errors are safe to log because they contain only fixed reasons.
func ParseUpstreamURL(rawURL string) (*url.URL, error) {
	target, err := url.Parse(rawURL)
	if err != nil {
		// The parser error can contain the raw URL and other input details.
		return nil, errors.New("malformed URL")
	}

	switch {
	case target.User != nil:
		return nil, errors.New("user information is not allowed")
	case target.Scheme != "http" && target.Scheme != "https":
		return nil, errors.New("scheme must be HTTP or HTTPS")
	case target.Opaque != "":
		return nil, errors.New("opaque URLs are not allowed")
	case target.Hostname() == "":
		return nil, errors.New("hostname is required")
	case target.RawQuery != "" || target.ForceQuery:
		return nil, errors.New("query strings are not allowed")
	case target.Fragment != "" || target.RawFragment != "":
		return nil, errors.New("fragments are not allowed")
	case target.Path != "" && target.Path != "/":
		return nil, errors.New("custom base paths are not allowed")
	case strings.HasSuffix(target.Host, ":"):
		return nil, errors.New("empty port")
	}

	if port := target.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, errors.New("port must be between 1 and 65535")
		}
	}

	return target, nil
}
