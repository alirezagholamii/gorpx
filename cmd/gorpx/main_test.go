package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alirezagholamii/gorpx/internal/proxy"
)

type healthRunnerFunc func(context.Context)

func (f healthRunnerFunc) Run(ctx context.Context) {
	f(ctx)
}

func TestServeBindFailure(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	started := make(chan struct{})
	runner := healthRunnerFunc(func(context.Context) {
		close(started)
	})
	srv := &http.Server{Addr: occupied.Addr().String()}

	err = serve(ctx, cancel, srv, nil, []proxy.HealthRunner{runner}, "", time.Second)
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("serve() error = %v, want address already in use", err)
	}
	select {
	case <-started:
		t.Fatal("health worker started after bind failure")
	default:
	}
}

func TestServeManagementBindFailure(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { occupied.Close() })
	available, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	app := &http.Server{Addr: available.Addr().String()}
	if err := available.Close(); err != nil {
		t.Fatal(err)
	}
	management := &http.Server{Addr: occupied.Addr().String()}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	started := make(chan struct{})
	runner := healthRunnerFunc(func(context.Context) { close(started) })
	err = serve(ctx, cancel, app, management, []proxy.HealthRunner{runner}, "", time.Second)
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "listen for metrics") {
		t.Fatalf("serve() error = %v, want metrics address already in use", err)
	}
	select {
	case <-started:
		t.Fatal("health worker started after management bind failure")
	default:
	}
	rebound, err := net.Listen("tcp", app.Addr)
	if err != nil {
		t.Fatalf("application listener was not released: %v", err)
	}
	rebound.Close()
}

func TestServeManagementShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	signalCtx, signal := context.WithCancel(ctx)
	defer signal()
	app := &http.Server{Addr: "127.0.0.1:0"}
	metricsAddr := make(chan string, 1)
	scrapeStarted := make(chan struct{})
	releaseScrape := make(chan struct{})
	management := &http.Server{
		Addr: "127.0.0.1:0",
		BaseContext: func(listener net.Listener) context.Context {
			metricsAddr <- listener.Addr().String()
			return ctx
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(scrapeStarted)
			select {
			case <-releaseScrape:
				io.WriteString(w, "scrape finished")
			case <-r.Context().Done():
			}
		}),
	}
	appStopping := make(chan struct{})
	metricsStopping := make(chan struct{})
	app.RegisterOnShutdown(func() { close(appStopping) })
	management.RegisterOnShutdown(func() { close(metricsStopping) })
	serveDone := make(chan error, 1)
	go func() { serveDone <- serve(signalCtx, signal, app, management, nil, "", 2*time.Second) }()

	var endpoint string
	select {
	case addr := <-metricsAddr:
		endpoint = "http://" + addr + "/metrics"
	case err := <-serveDone:
		t.Fatalf("server exited before starting: %v", err)
	case <-ctx.Done():
		t.Fatal("metrics server did not start")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		body string
		err  error
	}
	scrapeDone := make(chan result, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			scrapeDone <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		scrapeDone <- result{body: string(body), err: err}
	}()
	select {
	case <-scrapeStarted:
	case <-ctx.Done():
		t.Fatal("scrape did not start")
	}
	signal()
	for _, stopping := range []<-chan struct{}{appStopping, metricsStopping} {
		select {
		case <-stopping:
		case <-ctx.Done():
			t.Fatal("one server did not begin shutting down")
		}
	}
	select {
	case err := <-serveDone:
		t.Fatalf("serve returned before the active scrape finished: %v", err)
	default:
	}
	close(releaseScrape)
	select {
	case got := <-scrapeDone:
		if got.err != nil || got.body != "scrape finished" {
			t.Fatalf("scrape = %q, error = %v", got.body, got.err)
		}
	case <-ctx.Done():
		t.Fatal("scrape did not finish")
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("servers did not shut down")
	}
}

func TestServeShutdownTimeout(t *testing.T) {
	testCtx, cancelTest := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelTest()
	signalCtx, signal := context.WithCancel(testCtx)
	defer signal()

	addr := make(chan string, 1)
	requestStarted := make(chan struct{})
	requestStopped := make(chan struct{})
	srv := &http.Server{
		Addr: "127.0.0.1:0",
		BaseContext: func(listener net.Listener) context.Context {
			addr <- listener.Addr().String()
			return testCtx
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(requestStarted)
			<-r.Context().Done()
			close(requestStopped)
		}),
	}

	workerStarted := make(chan struct{})
	workerStopped := make(chan struct{})
	runner := healthRunnerFunc(func(ctx context.Context) {
		close(workerStarted)
		<-ctx.Done()
		close(workerStopped)
	})

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serve(signalCtx, signal, srv, nil, []proxy.HealthRunner{runner}, "", 0)
	}()

	var endpoint string
	select {
	case address := <-addr:
		endpoint = "http://" + address
	case err := <-serveDone:
		t.Fatalf("server exited before starting: %v", err)
	case <-testCtx.Done():
		t.Fatal("server did not start")
	}

	req, err := http.NewRequestWithContext(testCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	requestDone := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		requestDone <- err
	}()

	for _, started := range []<-chan struct{}{workerStarted, requestStarted} {
		select {
		case <-started:
		case <-testCtx.Done():
			t.Fatal("health worker or HTTP request did not start")
		}
	}
	signal()

	select {
	case err := <-serveDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("serve() error = %v, want shutdown deadline exceeded", err)
		}
	case <-testCtx.Done():
		t.Fatal("server did not exit")
	}
	select {
	case <-workerStopped:
	default:
		t.Fatal("serve returned before the health worker stopped")
	}
	select {
	case <-requestStopped:
	case <-testCtx.Done():
		t.Fatal("force-close did not cancel the active request")
	}
	select {
	case err := <-requestDone:
		if err == nil || testCtx.Err() != nil {
			t.Fatalf("HTTP request error = %v, want a closed connection before the test deadline", err)
		}
	case <-testCtx.Done():
		t.Fatal("client connection was left open")
	}
}
