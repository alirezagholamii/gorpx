package server

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/alirezagholamii/gorpx/internal/config"
	"github.com/alirezagholamii/gorpx/internal/proxy"
	"github.com/alirezagholamii/gorpx/internal/router"
)

// runtimeManager stays installed for the lifetime of the application server.
type runtimeManager struct {
	mu            sync.RWMutex
	current       *generation
	stopping      bool
	retiring      sync.WaitGroup
	ObserveReload func(bool)
}

func (m *runtimeManager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Register before releasing the read lock. Once publish returns, no
	// request can still be about to Add to the retired generation.
	m.mu.RLock()
	g := m.current
	if g == nil {
		m.mu.RUnlock()
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		return
	}
	g.requests.Add(1)
	m.mu.RUnlock()

	defer g.requests.Done()
	g.ServeHTTP(w, r)
}

// publish installs a fresh generation. The caller owns the returned generation
// and may wait for its requests without blocking dispatch to the replacement.
// A retired generation must never be published again.
func (m *runtimeManager) publish(next *generation) *generation {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.publishLocked(next)
}

func (m *runtimeManager) publishLocked(next *generation) *generation {
	old := m.current
	next.id = 1
	if old != nil {
		next.id = old.id + 1
	}
	next.activateMetrics()
	m.current = next
	return old
}

// StartRuntime takes over the initial runners after both listeners bind.
// Call it once before TrackUpgrades wraps the application handler.
func StartRuntime(srv *http.Server, runners []proxy.HealthRunner) *runtimeManager {
	m, ok := srv.Handler.(*runtimeManager)
	if !ok {
		// Plain HTTP servers can share the same runner and drain lifecycle.
		handler := srv.Handler
		if handler == nil {
			handler = http.DefaultServeMux
		}
		m = &runtimeManager{}
		m.publish(&generation{Handler: handler, routes: &router.Router{}})
		srv.Handler = m
	}
	if m.current.collector != nil {
		m.ObserveReload = m.current.collector.RegisterReloads()
	}
	m.current.startHealth(runners)
	return m
}

// Reload is called by the serialized reload worker with a validated config.
func (m *runtimeManager) Reload(ctx context.Context, cfg config.Config) error {
	m.mu.RLock()
	old, stopping := m.current, m.stopping
	m.mu.RUnlock()
	if stopping || ctx.Err() != nil {
		return context.Canceled
	}
	next, err := old.prepareReload(cfg)
	if err != nil {
		return err
	}
	return m.activate(ctx, old, next)
}

func (m *runtimeManager) activate(ctx context.Context, old, next *generation) error {
	m.mu.Lock()
	if m.stopping || ctx.Err() != nil || m.current != old {
		m.mu.Unlock()
		next.CloseIdleConnections()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("runtime no longer accepting this replacement")
	}
	m.publishLocked(next)
	next.startHealth(next.routes.Runners)
	m.retiring.Add(1)
	m.mu.Unlock()

	old.cancelHealth()
	go func() {
		defer m.retiring.Done()
		old.drain()
	}()
	return nil
}

// BeginShutdown blocks publication while HTTP and upgrades drain normally.
func (m *runtimeManager) BeginShutdown() {
	m.mu.Lock()
	m.stopping = true
	m.mu.Unlock()
}

// Shutdown runs after HTTP shutdown. Seal dispatch even on force-close so
// a late handler cannot register after the final request wait has started.
func (m *runtimeManager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.stopping = true
	last := m.current
	m.current = nil
	m.mu.Unlock()

	last.cancelHealth()
	last.workers.Wait()
	done := make(chan struct{})
	go func() {
		last.drain()
		m.retiring.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
