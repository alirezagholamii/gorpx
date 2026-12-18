package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

func writeReloadConfig(t *testing.T, path, route string) {
	t.Helper()
	data := fmt.Sprintf("server: {address: ':8080'}\nroutes: [{path: /%s/, upstreams: ['http://localhost:3000']}]\n", route)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReloadWorkerCoalescesAndRereads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gorpx.yaml")
	writeReloadConfig(t, path, "first")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	signals := make(chan os.Signal, 1)
	entered := make(chan string, 3)
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runReloadWorker(ctx, signals, path, nil, func(ctx context.Context, cfg config.Config) error {
			route := cfg.Routes[0].Path
			entered <- route
			if route == "/first/" {
				select {
				case <-release:
					return errors.New("restart required for server.address")
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		})
	}()
	signals <- os.Interrupt
	select {
	case got := <-entered:
		if got != "/first/" {
			t.Fatalf("first route = %q", got)
		}
	case <-ctx.Done():
		t.Fatal("first reload did not start")
	}
	for range 50 {
		select {
		case signals <- os.Interrupt:
		default:
		}
	}
	writeReloadConfig(t, path, "latest")
	close(signals)
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("reload worker stalled")
	}
	if len(entered) != 1 || <-entered != "/latest/" {
		t.Fatal("expected exactly one follow-up attempt using the latest file")
	}
}

func TestReloadWorkerStopsWithPendingSignal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gorpx.yaml")
	writeReloadConfig(t, path, "active")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	signals := make(chan os.Signal, 1)
	signals <- os.Interrupt
	entered := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runReloadWorker(ctx, signals, path, nil, func(ctx context.Context, _ config.Config) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reload did not start")
	}
	signals <- os.Interrupt
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop after cancellation")
	}
}

func TestReloadWorkerRejectsInvalidYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gorpx.yaml")
	if err := os.WriteFile(path, []byte("secret_field: secret_value"), 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)

	signals := make(chan os.Signal)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	var applied int
	go func() {
		defer close(done)
		runReloadWorker(ctx, signals, path, nil, func(context.Context, config.Config) error {
			applied++
			return nil
		})
	}()
	select {
	case signals <- os.Interrupt:
	case <-ctx.Done():
		t.Fatal("worker did not receive signal")
	}
	close(signals)
	<-done
	if applied != 0 || strings.Contains(logs.String(), "secret") || !strings.Contains(logs.String(), "configuration reload rejected") {
		t.Fatalf("applied %d, logs %s", applied, logs.String())
	}
}
