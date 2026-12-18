package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

func TestRuntimeDrainsAfterHandlerReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		old := &generation{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release
			w.WriteHeader(http.StatusAccepted)
		})}
		manager := &runtimeManager{}
		manager.publish(old)
		response := httptest.NewRecorder()
		go manager.ServeHTTP(response, httptest.NewRequest("GET", "/", nil))
		<-entered

		retired := manager.publish(&generation{Handler: http.NotFoundHandler()})
		if retired != old {
			t.Fatal("wrong generation retired")
		}
		drained := make(chan struct{})
		go func() {
			retired.requests.Wait()
			close(drained)
		}()
		w := httptest.NewRecorder()
		manager.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("replacement status = %d", w.Code)
		}
		synctest.Wait()
		select {
		case <-drained:
			t.Fatal("generation drained while handler was blocked")
		default:
		}
		close(release)
		<-drained
		if response.Code != http.StatusAccepted {
			t.Fatalf("old status = %d", response.Code)
		}
	})
}

func TestRuntimePanicReleasesRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := &runtimeManager{}
		manager.publish(&generation{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		})})
		func() {
			defer func() {
				if got := recover(); got != http.ErrAbortHandler {
					t.Fatalf("panic = %v", got)
				}
			}()
			manager.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		}()
		retired := manager.publish(&generation{Handler: http.NotFoundHandler()})
		retired.requests.Wait()
	})
}

func TestRuntimeConcurrentPublication(t *testing.T) {
	manager := &runtimeManager{}
	var violations atomic.Int64
	install := func() (*generation, *atomic.Bool) {
		drained := &atomic.Bool{}
		old := manager.publish(&generation{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			if drained.Load() {
				violations.Add(1)
			}
		})})
		return old, drained
	}
	_, previous := install()
	start := make(chan struct{})
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			req := httptest.NewRequest("GET", "/", nil)
			w := httptest.NewRecorder()
			<-start
			for range 1000 {
				manager.ServeHTTP(w, req)
			}
		})
	}
	close(start)
	for range 200 {
		old, next := install()
		old.requests.Wait()
		previous.Store(true)
		previous = next
	}
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch stalled during publication")
	}
	if n := violations.Load(); n != 0 {
		t.Fatalf("%d requests used drained generations", n)
	}
}

func TestRuntimeRejectsPreparedGenerationDuringShutdown(t *testing.T) {
	cfg := config.ApplyDefaults(config.Config{
		Server: config.Server{Address: ":8080", Metrics: &config.Metrics{}},
		Routes: []config.Route{{Path: "/files/", Root: t.TempDir()}},
	})
	srv, runners, _, err := newApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m := StartRuntime(srv, runners)
	old := m.current
	next, err := old.prepareReload(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.BeginShutdown()
	if err := m.activate(t.Context(), old, next); err == nil {
		t.Fatal("published during shutdown")
	}
	if m.current != old || next.cancelHealth != nil {
		t.Fatal("rejected candidate became active")
	}
	if err := m.Reload(t.Context(), cfg); err == nil {
		t.Fatal("accepted another reload during shutdown")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("late dispatch status = %d", w.Code)
	}
}

func TestRuntimeRepeatedRetirement(t *testing.T) {
	cfg := config.ApplyDefaults(config.Config{
		Server: config.Server{Address: ":8080"},
		Routes: []config.Route{{Path: "/files/", Root: t.TempDir()}},
	})
	srv, runners, _, err := newApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m := StartRuntime(srv, runners)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for i := range 50 {
		if err := m.Reload(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		if m.current.id != uint64(i+2) {
			t.Fatalf("unexpected generation %d", m.current.id)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("generation %d status %d", i+2, w.Code)
		}
	}
	m.BeginShutdown()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}
