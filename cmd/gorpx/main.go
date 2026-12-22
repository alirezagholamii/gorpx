package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/proxy"
	"github.com/alirezagholamii/gorpx/internal/server"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	if err := run(); err != nil {
		slog.Error("Gorpx failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "gorpx.yaml", "config file path")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	srv, management, runners, err := server.NewWithManagement(cfg)
	if err != nil {
		return err
	}

	signalCtx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	return serve(signalCtx, stop, srv, management, runners, *configPath, 10*time.Second)
}

func serve(
	signalCtx context.Context,
	stop context.CancelFunc,
	srv *http.Server,
	management *http.Server,
	runners []proxy.HealthRunner,
	configPath string,
	shutdownTimeout time.Duration,
) error {
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", srv.Addr, err)
	}
	defer listener.Close()

	var managementListener net.Listener
	if management != nil {
		managementListener, err = net.Listen("tcp", management.Addr)
		if err != nil {
			return fmt.Errorf("listen for metrics on %s: %w", management.Addr, err)
		}
		defer managementListener.Close()
	}

	runtime := server.StartRuntime(srv, runners)
	shutdown := server.TrackUpgrades(srv)
	signals, unsubscribe := subscribeReload()
	defer unsubscribe()
	reloadCtx, cancelReload := context.WithCancel(signalCtx)
	defer cancelReload()
	reloadDone := make(chan struct{})
	go func() {
		defer close(reloadDone)
		runReloadWorker(reloadCtx, signals, configPath, runtime.ObserveReload, runtime.Reload)
	}()

	serverCount := 1
	if management != nil {
		serverCount++
	}
	serverErr := make(chan error, serverCount)

	start := func(name string, srv *http.Server, listener net.Listener) {
		go func() {
			err := srv.Serve(listener)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				serverErr <- fmt.Errorf("%s server failed: %w", name, err)
				return
			}
			serverErr <- nil
		}()
	}

	start("HTTP", srv, listener)
	slog.Info("Gorpx listening", "address", listener.Addr().String())
	if management != nil {
		start("metrics", management, managementListener)
		slog.Info("Gorpx metrics listening", "address", managementListener.Addr().String())
	}

	var serveErr error
	select {
	case serveErr = <-serverErr:
		serverCount--

	case <-signalCtx.Done():
		slog.Info("Shutting down Gorpx...")
	}

	runtime.BeginShutdown()
	cancelReload()
	stop()

	shutdownCtx, cancel := context.WithTimeout(
		context.Background(),
		shutdownTimeout,
	)
	defer cancel()

	var managementDone chan error
	if management != nil {
		managementDone = make(chan error, 1)
		go func() {
			err := management.Shutdown(shutdownCtx)
			if err != nil {
				err = fmt.Errorf("metrics shutdown failed: %w", errors.Join(err, management.Close()))
			}
			managementDone <- err
		}()
	}

	shutdownErr := shutdown(shutdownCtx)
	shutdownErr = errors.Join(shutdownErr, runtime.Shutdown(shutdownCtx))
	// A filesystem read can outlast cancellation. Never extend the shared
	// shutdown deadline waiting for it. Publication is already disabled.
	select {
	case <-reloadDone:
	case <-shutdownCtx.Done():
		shutdownErr = errors.Join(shutdownErr, shutdownCtx.Err())
	}
	if managementDone != nil {
		shutdownErr = errors.Join(shutdownErr, <-managementDone)
	}
	for range serverCount {
		serveErr = errors.Join(serveErr, <-serverErr)
	}
	if err := errors.Join(serveErr, shutdownErr); err != nil {
		return err
	}

	slog.Info("Gorpx stopped")
	return nil
}
