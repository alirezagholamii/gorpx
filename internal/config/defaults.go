package config

import "slices"

func ApplyDefaults(cfg Config) Config {
	defaults := Default()

	if cfg.Server.ReadHeaderTimeout == "" {
		cfg.Server.ReadHeaderTimeout =
			defaults.Server.ReadHeaderTimeout
	}

	if cfg.Server.BodyReadTimeout == "" {
		cfg.Server.BodyReadTimeout = defaults.Server.BodyReadTimeout
	}

	if cfg.Server.IdleTimeout == "" {
		cfg.Server.IdleTimeout =
			defaults.Server.IdleTimeout
	}

	if cfg.Server.MaxHeaderBytes == 0 {
		cfg.Server.MaxHeaderBytes = defaults.Server.MaxHeaderBytes
	}

	if cfg.Server.MaxBodyBytes == 0 {
		cfg.Server.MaxBodyBytes = defaults.Server.MaxBodyBytes
	}

	if limit := cfg.Server.RateLimit; limit != nil && limit.MaxClients == nil {
		updated := *limit
		maxClients := RateLimitInt(10_000)
		updated.MaxClients = &maxClients
		cfg.Server.RateLimit = &updated
	}

	if metrics := cfg.Server.Metrics; metrics != nil && metrics.Address == "" {
		updated := *metrics
		updated.Address = defaultMetricsAddress
		cfg.Server.Metrics = &updated
	}

	cfg.Routes = slices.Clone(cfg.Routes)
	for i := range cfg.Routes {
		hc := cfg.Routes[i].HealthCheck
		if hc == nil {
			continue
		}

		updated := *hc

		if updated.Path == "" {
			updated.Path = "/health"
		}
		if updated.Interval == "" {
			updated.Interval = "10s"
		}
		if updated.Timeout == "" {
			updated.Timeout = "2s"
		}

		cfg.Routes[i].HealthCheck = &updated
	}

	return cfg
}
