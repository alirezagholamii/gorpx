package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

// runReloadWorker runs separately from the shutdown select. The one-slot
// signal channel retains at most one pending attempt while apply is busy.
// apply must check for shutdown at publication and return only safe errors.
func runReloadWorker(
	ctx context.Context,
	signals <-chan os.Signal,
	path string,
	observe func(bool),
	apply func(context.Context, config.Config) error,
) {
	if signals == nil {
		return
	}
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-signals:
			if !ok || ctx.Err() != nil {
				return
			}
		}

		started := time.Now()
		log := slog.With("trigger", "sighup", "attempt", attempt)
		log.Info("configuration reload requested")
		cfg, err := config.LoadForReload(path)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			log.Info("configuration reload validated", "routes", len(cfg.Routes))
			err = apply(ctx, cfg)
		}
		if err != nil && ctx.Err() != nil {
			return
		}
		if observe != nil {
			observe(err == nil)
		}
		duration := time.Since(started).Milliseconds()
		if err != nil {
			log.Error("configuration reload rejected", "error", err, "duration_ms", duration)
			continue
		}
		log.Info("configuration reload activated", "duration_ms", duration)
	}
}
