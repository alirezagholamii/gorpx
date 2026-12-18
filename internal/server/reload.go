package server

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

// processSettings contains only values fixed when the servers start.
// A defaulted metrics address is empty only when metrics are disabled.
type processSettings struct {
	address           string
	readHeaderTimeout time.Duration
	idleTimeout       time.Duration
	maxHeaderBytes    int
	metricsAddress    string
}

func settingsFor(s config.Server) (processSettings, error) {
	settings := processSettings{address: s.Address, maxHeaderBytes: s.MaxHeaderBytes}
	var err error
	settings.readHeaderTimeout, err = time.ParseDuration(s.ReadHeaderTimeout)
	if err != nil {
		return processSettings{}, errors.New("invalid server.read_header_timeout")
	}
	settings.idleTimeout, err = time.ParseDuration(s.IdleTimeout)
	if err != nil {
		return processSettings{}, errors.New("invalid server.idle_timeout")
	}
	if s.Metrics != nil {
		settings.metricsAddress = s.Metrics.Address
	}
	return settings, nil
}

func (s processSettings) compatible(next processSettings) error {
	var fields []string
	if s.address != next.address {
		fields = append(fields, "server.address")
	}
	if s.readHeaderTimeout != next.readHeaderTimeout {
		fields = append(fields, "server.read_header_timeout")
	}
	if s.idleTimeout != next.idleTimeout {
		fields = append(fields, "server.idle_timeout")
	}
	if s.maxHeaderBytes != next.maxHeaderBytes {
		fields = append(fields, "server.max_header_bytes")
	}
	if s.metricsAddress != next.metricsAddress {
		if s.metricsAddress == "" || next.metricsAddress == "" {
			fields = append(fields, "server.metrics")
		} else {
			fields = append(fields, "server.metrics.address")
		}
	}
	if len(fields) > 0 {
		return fmt.Errorf("restart required for %s", strings.Join(fields, ", "))
	}
	return nil
}

// prepareReload accepts a validated, defaulted configuration and returns
// only safe diagnostics for the reload log.
func (g *generation) prepareReload(cfg config.Config) (*generation, error) {
	settings, err := settingsFor(cfg.Server)
	if err != nil {
		return nil, err
	}
	if err := g.settings.compatible(settings); err != nil {
		return nil, err
	}
	candidate, err := newGeneration(cfg, settings, g.collector, g.limiter)
	if err != nil {
		return nil, errors.New("cannot build application handler")
	}
	return candidate, nil
}
