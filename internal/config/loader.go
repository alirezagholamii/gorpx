package config

import (
	"errors"
	"fmt"
	"io"
	"os"

	"go.yaml.in/yaml/v3"
)

// loadError separates a safe diagnostic from the detailed startup error.
type loadError struct {
	reason string
	err    error
}

func (e *loadError) Error() string { return e.err.Error() }
func (e *loadError) Unwrap() error { return e.err }

func Load(path string) (Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return Config{}, &loadError{reason: "cannot open configuration file", err: fmt.Errorf("open config: %w", err)}
	}
	defer file.Close()

	var cfg Config

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)

	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, &loadError{reason: "invalid YAML or unknown configuration field", err: fmt.Errorf("decode config: %w", err)}
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		const reason = "config must contain exactly one YAML document"
		return Config{}, &loadError{reason: reason, err: fmt.Errorf(reason)}
	}

	cfg = ApplyDefaults(cfg)

	if err := Validate(cfg); err != nil {
		return Config{}, &loadError{reason: "invalid configuration settings", err: fmt.Errorf("validate config: %w", err)}
	}

	return cfg, nil
}

// LoadForReload strips decoder and validation details that may include
// sensitive configuration values before errors reach the reload log.
func LoadForReload(path string) (Config, error) {
	cfg, err := Load(path)
	if err == nil {
		return cfg, nil
	}
	var load *loadError
	if errors.As(err, &load) {
		return Config{}, errors.New(load.reason)
	}
	return Config{}, errors.New("cannot load configuration")
}
