//go:build unix

package main

import (
	"os"
	"os/signal"
	"syscall"
)

// Keep the subscription until shutdown finishes. Restoring the default
// SIGHUP disposition earlier could terminate the process during draining.
func subscribeReload() (<-chan os.Signal, func()) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	return signals, func() { signal.Stop(signals) }
}
