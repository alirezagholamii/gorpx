package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gorpx.yaml")

	data := []byte(`
server:
  address: ":9090"
  body_read_timeout: 750ms

routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
      - http://localhost:3001
`)

	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Server.Address != ":9090" {
		t.Errorf(
			"address = %q, want :9090",
			cfg.Server.Address,
		)
	}
	if cfg.Server.BodyReadTimeout != "750ms" {
		t.Errorf("body read timeout = %q, want 750ms", cfg.Server.BodyReadTimeout)
	}

	if len(cfg.Routes) != 1 {
		t.Fatalf("routes = %d, want 1", len(cfg.Routes))
	}

	if got := cfg.Routes[0].Upstreams; len(got) != 2 || got[0] != "http://localhost:3000" || got[1] != "http://localhost:3001" {
		t.Errorf("upstreams = %v, want both configured destinations in order", got)
	}

	if cfg.Routes[0].Path != "/api/" {
		t.Errorf(
			"path = %q, want /api/",
			cfg.Routes[0].Path,
		)
	}
}

func TestLoadDefaultTimeouts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	content := []byte(`
server:
  address: ":8080"

routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
`)

	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Server.ReadHeaderTimeout != "5s" {
		t.Errorf(
			"ReadHeaderTimeout = %q, want 5s",
			cfg.Server.ReadHeaderTimeout,
		)
	}
	if cfg.Server.BodyReadTimeout != "30s" {
		t.Errorf("body read timeout = %q, want 30s", cfg.Server.BodyReadTimeout)
	}

	if cfg.Server.IdleTimeout != "60s" {
		t.Errorf(
			"IdleTimeout = %q, want 60s",
			cfg.Server.IdleTimeout,
		)
	}
}

func TestLoadDefaultRequestLimits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	content := []byte(`
server:
  address: ":8080"

routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
`)

	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Server.MaxHeaderBytes != 16<<10 {
		t.Errorf(
			"MaxHeaderBytes = %d, want %d",
			cfg.Server.MaxHeaderBytes,
			16<<10,
		)
	}

	if cfg.Server.MaxBodyBytes != 10<<20 {
		t.Errorf(
			"MaxBodyBytes = %d, want %d",
			cfg.Server.MaxBodyBytes,
			10<<20,
		)
	}
}

func TestLoadRateLimit(t *testing.T) {
	const routes = "\nroutes:\n  - path: /api/\n    upstreams: [http://localhost:3000]\n"
	const valid = "\n    requests_per_second: 10\n    burst: 20\n"
	tests := []struct {
		name    string
		block   string
		wantMax RateLimitInt
		wantErr string
	}{
		{name: "omitted"},
		{name: "null block", block: " null\n"},
		{name: "default capacity", block: valid, wantMax: 10_000},
		{name: "null capacity", block: valid + "    max_clients: null\n", wantMax: 10_000},
		{name: "custom capacity", block: valid + "    max_clients: 25\n", wantMax: 25},
		{name: "empty block", block: " {}\n", wantErr: "requests_per_second"},
		{name: "zero rate", block: "\n    requests_per_second: 0\n    burst: 20\n", wantErr: "requests_per_second"},
		{name: "negative burst", block: "\n    requests_per_second: 10\n    burst: -1\n", wantErr: "burst"},
		{name: "burst overflow", block: "\n    requests_per_second: 10\n    burst: 9223372037\n", wantErr: "9223372037"},
		{name: "fractional rate", block: "\n    requests_per_second: 1.5\n    burst: 20\n", wantErr: "must be an integer"},
		{name: "zero capacity", block: valid + "    max_clients: 0\n", wantErr: "max_clients"},
		{name: "unknown field", block: valid + "    max_client: 25\n", wantErr: "field max_client not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yaml := "server:\n  address: ':8080'\n"
			if tt.block != "" {
				yaml += "  rate_limit:" + tt.block
			}
			path := filepath.Join(t.TempDir(), "gorpx.yaml")
			if err := os.WriteFile(path, []byte(yaml+routes), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			limit := cfg.Server.RateLimit
			if tt.wantMax == 0 {
				if limit != nil {
					t.Fatalf("rate limit = %+v, want nil", limit)
				}
				return
			}
			if limit == nil || limit.RequestsPerSecond != 10 || limit.Burst != 20 || limit.MaxClients == nil {
				t.Fatalf("rate limit = %+v, want rate 10, burst 20 and a client cap", limit)
			}
			if *limit.MaxClients != tt.wantMax {
				t.Errorf("max_clients = %d, want %d", *limit.MaxClients, tt.wantMax)
			}
		})
	}
}
