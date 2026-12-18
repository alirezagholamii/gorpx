//go:build unix

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

func TestReloadSIGHUP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if os.Getenv("GORPX_TEST_HUP_CHILD") != "1" {
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReloadSIGHUP$")
		child.Env = append(os.Environ(), "GORPX_TEST_HUP_CHILD=1")
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("SIGHUP subprocess: %v\n%s", err, output)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "gorpx.yaml")
	writeReloadConfig(t, path, "signal")
	signals, stop := subscribeReload()
	defer stop()
	if cap(signals) != 1 {
		t.Fatalf("signal capacity = %d, want 1", cap(signals))
	}
	// Send only to this isolated child after synchronous registration.
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	var got string
	runReloadWorker(ctx, signals, path, nil, func(_ context.Context, cfg config.Config) error {
		got = cfg.Routes[0].Path
		cancel()
		return nil
	})
	if got != "/signal/" {
		t.Fatalf("SIGHUP route = %q", got)
	}
}
