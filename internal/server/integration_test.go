package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alirezagholamii/gorpx/internal/config"
)

func TestIntegration(t *testing.T) {
	// Create a test backend.
	backend := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("API: " + r.URL.Path))
		},
	))
	defer backend.Close()

	// Create a temporary static file.
	dir := t.TempDir()

	err := os.WriteFile(
		filepath.Join(dir, "hello.txt"),
		[]byte("Hello from static"),
		0600,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Configure Gorpx.
	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{backend.URL},
			},
			{
				Path: "/static/",
				Root: dir,
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Start Gorpx using a test HTTP server.
	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	tests := []struct {
		name       string
		path       string
		wantStatus int
		wantBody   string
	}{
		{
			name:       "health",
			path:       "/health",
			wantStatus: 200,
			wantBody:   "OK",
		},
		{
			name:       "reverse proxy",
			path:       "/api/users",
			wantStatus: 200,
			wantBody:   "API: /api/users",
		},
		{
			name:       "static file",
			path:       "/static/hello.txt",
			wantStatus: 200,
			wantBody:   "Hello from static",
		},
		{
			name:       "not found",
			path:       "/unknown",
			wantStatus: 404,
			wantBody:   "404 page not found\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := http.Get(gorpx.URL + tt.path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}

			if resp.StatusCode != tt.wantStatus {
				t.Errorf(
					"status = %d, want %d",
					resp.StatusCode,
					tt.wantStatus,
				)
			}

			if string(body) != tt.wantBody {
				t.Errorf(
					"body = %q, want %q",
					string(body),
					tt.wantBody,
				)
			}
		})
	}
}

func TestIntegrationRateLimit(t *testing.T) {
	var upstreamRequests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Server: config.Server{Address: "127.0.0.1:8080", MaxBodyBytes: 4},
		Routes: []config.Route{
			{Path: "/api/", Upstreams: []string{upstream.URL}},
			{Path: "/static/", Root: root},
		},
	}

	type requestCase struct {
		name         string
		method       string
		path         string
		body         string
		forwardedFor string
		status       int
	}
	tests := []struct {
		name         string
		limit        *config.RateLimit
		requests     []requestCase
		wantUpstream int64
	}{
		{
			name: "disabled",
			requests: []requestCase{
				{name: "first proxy request", method: "GET", path: "/api/", status: 204},
				{name: "second proxy request", method: "GET", path: "/api/", status: 204},
			},
			wantUpstream: 2,
		},
		{
			name:  "enabled with static admission",
			limit: &config.RateLimit{RequestsPerSecond: 1, Burst: 1},
			requests: []requestCase{
				{name: "static request spends token", method: "GET", path: "/static/hello.txt", status: 200},
				{name: "proxy shares budget", method: "GET", path: "/api/", forwardedFor: "203.0.113.11", status: 429},
				{name: "static is also limited", method: "GET", path: "/static/hello.txt", status: 429},
				{name: "health GET", method: "GET", path: "/health", status: 200},
				{name: "health HEAD", method: "HEAD", path: "/health", status: 200},
				{name: "greeting", method: "GET", path: "/", status: 200},
				{name: "declared body limit takes precedence", method: "POST", path: "/api/", body: "too large", status: 413},
			},
		},
		{
			name:  "enabled with proxy admission",
			limit: &config.RateLimit{RequestsPerSecond: 1, Burst: 1},
			requests: []requestCase{
				{name: "proxy request spends token", method: "GET", path: "/api/", status: 204},
				{name: "static shares proxy budget", method: "GET", path: "/static/hello.txt", status: 429},
			},
			wantUpstream: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg.Server.RateLimit = tt.limit
			before := upstreamRequests.Load()
			srv, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			gorpx := httptest.NewServer(srv.Handler)
			defer gorpx.Close()
			client := gorpx.Client()
			client.Timeout = 5 * time.Second

			for _, request := range tt.requests {
				t.Run(request.name, func(t *testing.T) {
					req, err := http.NewRequest(request.method, gorpx.URL+request.path, strings.NewReader(request.body))
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("X-Forwarded-For", request.forwardedFor)
					req.Header.Set("X-Request-ID", "client-supplied")
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer resp.Body.Close()
					body, err := io.ReadAll(resp.Body)
					if err != nil {
						t.Fatal(err)
					}
					if resp.StatusCode != request.status {
						t.Fatalf("status = %d, want %d (body %q)", resp.StatusCode, request.status, body)
					}
					if request.status == http.StatusTooManyRequests {
						if id := resp.Header.Get("X-Request-ID"); id == "" || id == "client-supplied" {
							t.Errorf("X-Request-ID = %q, want a generated request ID", id)
						}
						if resp.Header.Get("Retry-After") != "1" || string(body) != "Too Many Requests\n" {
							t.Errorf("unexpected rate limit response: headers %v, body %q", resp.Header, body)
						}
					}
				})
			}
			if got := upstreamRequests.Load() - before; got != tt.wantUpstream {
				t.Errorf("upstream requests = %d, want %d", got, tt.wantUpstream)
			}
		})
	}
}

func TestIntegrationStreamedBodyLimit(t *testing.T) {
	received := make(chan int64, 1)

	// Backend counts the bytes it actually receives.
	upstream := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			n, _ := io.Copy(io.Discard, r.Body)
			received <- n
			w.WriteHeader(http.StatusOK)
		},
	))
	defer upstream.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{upstream.URL},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	// Send one byte more than the 10 MiB limit.
	body := strings.NewReader(
		strings.Repeat("x", (10<<20)+1),
	)

	req, err := http.NewRequest(
		http.MethodPost,
		gorpx.URL+"/api/upload",
		body,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Force an unknown-length, chunked request.
	req.ContentLength = -1

	client := &http.Client{
		Timeout: 10 * time.Second,
	}

	resp, err := client.Do(req)

	// The proxy may close the connection after the limit
	// is exceeded. A transport error is acceptable here.
	if err == nil {
		resp.Body.Close()
	}

	// Check what actually reached the upstream.
	select {
	case n := <-received:
		if n > 10<<20 {
			t.Errorf(
				"upstream received %d bytes, limit is %d",
				n,
				10<<20,
			)
		}

		t.Logf("upstream received %d bytes", n)

	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not finish reading")
	}
}

func TestIntegrationBodyReadTimeout(t *testing.T) {
	const readTimeout = 750 * time.Millisecond
	type uploadResult struct {
		body string
		err  error
	}
	uploads := make(chan uploadResult, 2)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		uploads <- uploadResult{body: string(body), err: err}
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(backend.Close)

	srv, err := New(config.Config{
		Server: config.Server{Address: "127.0.0.1:8080", BodyReadTimeout: readTimeout.String()},
		Routes: []config.Route{{Path: "/api/", Upstreams: []string{backend.URL}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	gorpx := httptest.NewServer(srv.Handler)
	t.Cleanup(gorpx.Close)
	client := gorpx.Client()
	client.Timeout = 5 * time.Second

	t.Run("stalled upload releases upstream", func(t *testing.T) {
		reader, writer := io.Pipe()
		defer writer.Close()
		requestDone := make(chan int, 1)
		go func() {
			resp, err := client.Post(gorpx.URL+"/api/upload", "text/plain", reader)
			if err != nil {
				requestDone <- 0 // The connection closed before an HTTP response.
				return
			}
			resp.Body.Close()
			requestDone <- resp.StatusCode
		}()
		if _, err := io.WriteString(writer, "a"); err != nil {
			t.Fatal(err)
		}

		// Keep the pipe open until Gorpx ends the upstream request.
		select {
		case got := <-uploads:
			if got.body != "a" || got.err == nil {
				t.Errorf("upstream read %q with error %v, want interrupted partial upload", got.body, got.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("upstream was still reading after the body read deadline")
		}
		writer.Close()
		if status := <-requestDone; status != 0 && status < 400 {
			t.Errorf("stalled upload returned status %d, want error or closed connection", status)
		}
	})

	t.Run("progressing upload and keep-alive", func(t *testing.T) {
		reader, writer := io.Pipe()
		defer writer.Close()
		writeDone := make(chan error, 1)
		go func() {
			defer writer.Close()
			for i, chunk := range []string{"a", "b", "c", "d"} {
				if i > 0 {
					time.Sleep(300 * time.Millisecond)
				}
				if _, err := io.WriteString(writer, chunk); err != nil {
					writeDone <- err
					return
				}
			}
			writeDone <- nil
		}()

		resp, err := client.Post(gorpx.URL+"/api/upload", "text/plain", reader)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if err := <-writeDone; err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("upload status = %d, want 204", resp.StatusCode)
		}
		if got := <-uploads; got.body != "abcd" || got.err != nil {
			t.Fatalf("upstream read %q with error %v, want complete upload", got.body, got.err)
		}

		time.Sleep(readTimeout)
		var reused bool
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, gorpx.URL+"/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err = client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !reused {
			t.Errorf("health status = %d, reused connection = %t, want 200 on the same connection", resp.StatusCode, reused)
		}
	})

	t.Run("server cleanup preserves keep-alive", func(t *testing.T) {
		client.CloseIdleConnections()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, gorpx.URL+"/health", strings.NewReader("complete body"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || string(body) != "OK" {
			t.Fatalf("health status = %d, body = %q, error = %v, want 200 and OK", resp.StatusCode, body, err)
		}

		// Wait past the body deadline before checking that the idle connection
		// is still available for the next request.
		time.Sleep(readTimeout)
		var reused bool
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, gorpx.URL+"/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err = client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !reused {
			t.Errorf("health status = %d, reused connection = %t, want 200 on the same connection", resp.StatusCode, reused)
		}
	})
}

func TestIntegrationUpstreamUnavailable(t *testing.T) {
	// Start an upstream to obtain a valid address.
	upstream := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		},
	))

	upstreamURL := upstream.URL

	// Stop the upstream before sending a request.
	upstream.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{upstreamURL},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	client := &http.Client{
		Timeout: 5 * time.Second,
	}

	// Request a resource from the unavailable upstream.
	resp, err := client.Get(gorpx.URL + "/api/users")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf(
			"status = %d, want %d",
			resp.StatusCode,
			http.StatusBadGateway,
		)
	}

	// Verify that Gorpx continues handling requests.
	health, err := client.Get(gorpx.URL + "/health")
	if err != nil {
		t.Fatalf("health check failed: %v", err)
	}
	defer health.Body.Close()

	if health.StatusCode != http.StatusOK {
		t.Errorf(
			"health status = %d, want %d",
			health.StatusCode,
			http.StatusOK,
		)
	}
}

func TestIntegrationUpstreamTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
				return

			case <-time.After(20 * time.Second):
				w.WriteHeader(http.StatusOK)
			}
		},
	))
	defer upstream.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{upstream.URL},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	client := &http.Client{
		Timeout: 25 * time.Second,
	}

	resp, err := client.Get(gorpx.URL + "/api/slow")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf(
			"status = %d, want %d",
			resp.StatusCode,
			http.StatusBadGateway,
		)
	}

	// Verify Gorpx remains responsive.
	health, err := client.Get(gorpx.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer health.Body.Close()

	if health.StatusCode != http.StatusOK {
		t.Errorf(
			"health status = %d, want %d",
			health.StatusCode,
			http.StatusOK,
		)
	}
}

func TestIntegrationStaticSecurity(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "public")

	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(root, "safe.txt"),
		[]byte("safe content"),
		0644,
	); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(base, "secret.txt"),
		[]byte("PRIVATE_SECRET"),
		0644,
	); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(
		"safe.txt",
		filepath.Join(root, "internal-link.txt"),
	); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(
		"../secret.txt",
		filepath.Join(root, "escape-link.txt"),
	); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path: "/static/",
				Root: root,
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	tests := []struct {
		name       string
		path       string
		wantStatus int
		wantBody   string
	}{
		{
			name:       "regular file",
			path:       "/static/safe.txt",
			wantStatus: http.StatusOK,
			wantBody:   "safe content",
		},
		{
			name:       "internal symlink",
			path:       "/static/internal-link.txt",
			wantStatus: http.StatusOK,
			wantBody:   "safe content",
		},
		{
			name:       "escaping symlink",
			path:       "/static/escape-link.txt",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "directory listing disabled",
			path:       "/static/",
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := gorpx.Client().Get(gorpx.URL + tt.path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}

			if resp.StatusCode != tt.wantStatus {
				t.Errorf(
					"status = %d, want %d",
					resp.StatusCode,
					tt.wantStatus,
				)
			}

			if tt.wantBody != "" &&
				string(body) != tt.wantBody {
				t.Errorf(
					"body = %q, want %q",
					body,
					tt.wantBody,
				)
			}

			if bytes.Contains(body, []byte("PRIVATE_SECRET")) {
				t.Fatal("security failure: secret file exposed")
			}
		})
	}
}

func TestIntegrationRequestID(t *testing.T) {
	var upstreamID string

	upstream := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			upstreamID = r.Header.Get("X-Request-ID")

			w.Header().Set("X-Request-ID", "upstream-id")
			w.WriteHeader(http.StatusOK)
		},
	))
	defer upstream.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{upstream.URL},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	req, err := http.NewRequest(
		http.MethodGet,
		gorpx.URL+"/api/test",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("X-Request-ID", "client-id")

	resp, err := gorpx.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	responseID := resp.Header.Get("X-Request-ID")

	if responseID == "" {
		t.Fatal("missing response request ID")
	}

	if responseID == "client-id" {
		t.Error("client-provided request ID was trusted")
	}

	if responseID == "upstream-id" {
		t.Error("upstream overwrote Gorpx request ID")
	}

	if responseID != upstreamID {
		t.Errorf(
			"response ID = %q, upstream received ID = %q",
			responseID,
			upstreamID,
		)
	}
}

func TestIntegrationUpstreamErrorRequestID(t *testing.T) {
	// Capture structured logs.
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	originalLogger := slog.Default()
	slog.SetDefault(logger)
	defer slog.SetDefault(originalLogger)

	// Create an upstream, then shut it down.
	upstream := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {},
	))
	upstreamURL := upstream.URL
	upstream.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{upstreamURL},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	client := gorpx.Client()
	client.Timeout = 5 * time.Second

	resp, err := client.Get(gorpx.URL + "/api/users")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf(
			"status = %d, want 502",
			resp.StatusCode,
		)
	}

	responseID := resp.Header.Get("X-Request-ID")
	if responseID == "" {
		t.Fatal("response missing request ID")
	}

	// Decode each JSON log entry.
	var accessID, errorID string

	for _, line := range bytes.Split(
		bytes.TrimSpace(logs.Bytes()),
		[]byte("\n"),
	) {
		var entry struct {
			Message   string `json:"msg"`
			RequestID string `json:"request_id"`
			Status    int    `json:"status"`
		}

		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("decode log: %v", err)
		}

		switch entry.Message {
		case "http request":
			if entry.Status != http.StatusBadGateway {
				t.Errorf("logged status = %d, want 502", entry.Status)
			}
			accessID = entry.RequestID

		case "upstream request failed":
			errorID = entry.RequestID
		}
	}

	if accessID != responseID {
		t.Errorf(
			"access log ID = %q, response ID = %q",
			accessID,
			responseID,
		)
	}

	if errorID != responseID {
		t.Errorf(
			"error log ID = %q, response ID = %q",
			errorID,
			responseID,
		)
	}
}

func TestIntegrationRouteSpecificTimeouts(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(200 * time.Millisecond):
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("upstream response"))

			case <-r.Context().Done():
				return
			}
		},
	))
	defer upstream.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:                  "/fast/",
				Upstreams:             []string{upstream.URL},
				ResponseHeaderTimeout: "50ms",
			},
			{
				Path:                  "/slow/",
				Upstreams:             []string{upstream.URL},
				ResponseHeaderTimeout: "1s",
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	tests := []struct {
		name       string
		path       string
		wantStatus int
	}{
		{
			name:       "short timeout",
			path:       "/fast/test",
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "long timeout",
			path:       "/slow/test",
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := gorpx.Client().Get(gorpx.URL + tt.path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tt.wantStatus {
				t.Errorf(
					"status = %d, want %d",
					resp.StatusCode,
					tt.wantStatus,
				)
			}
		})
	}
}

func TestIntegrationRoundRobin(t *testing.T) {
	backend := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(name))
			},
		))
	}

	first := backend("backend-a")
	defer first.Close()

	second := backend("backend-b")
	defer second.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path: "/api/",
				Upstreams: []string{
					first.URL,
					second.URL,
				},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	want := []string{
		"backend-a",
		"backend-b",
		"backend-a",
		"backend-b",
		"backend-a",
		"backend-b",
	}

	for i, expected := range want {
		resp, err := gorpx.Client().Get(
			gorpx.URL + "/api/test",
		)
		if err != nil {
			t.Fatal(err)
		}

		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()

		if readErr != nil {
			t.Fatal(readErr)
		}

		if resp.StatusCode != http.StatusOK {
			t.Fatalf(
				"request %d: status = %d, want 200",
				i+1,
				resp.StatusCode,
			)
		}

		if string(body) != expected {
			t.Errorf(
				"request %d: got %q, want %q",
				i+1,
				body,
				expected,
			)
		}
	}
}

func TestIntegrationRoundRobinUpstreamFailure(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("healthy"))
		},
	))
	defer healthy.Close()

	unavailable := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {},
	))

	unavailableURL := unavailable.URL
	unavailable.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path: "/api/",
				Upstreams: []string{
					healthy.URL,
					unavailableURL,
				},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	want := []int{
		http.StatusOK,
		http.StatusBadGateway,
		http.StatusOK,
		http.StatusBadGateway,
	}

	for i, wantStatus := range want {
		resp, err := gorpx.Client().Get(
			gorpx.URL + "/api/test",
		)
		if err != nil {
			t.Fatalf("request %d failed: %v", i+1, err)
		}

		_, readErr := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		if readErr != nil {
			t.Fatalf(
				"request %d: read response: %v",
				i+1,
				readErr,
			)
		}

		if resp.StatusCode != wantStatus {
			t.Errorf(
				"request %d: status = %d, want %d",
				i+1,
				resp.StatusCode,
				wantStatus,
			)
		}
	}

	resp, err := gorpx.Client().Get(gorpx.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf(
			"health status = %d, want 200",
			resp.StatusCode,
		)
	}
}

func TestIntegrationRequestIDConnectionHeader(t *testing.T) {
	var upstreamRequestID string

	upstream := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			upstreamRequestID = r.Header.Get("X-Request-ID")
			w.WriteHeader(http.StatusOK)
		},
	))
	defer upstream.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{upstream.URL},
			},
		},
	}

	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	req, err := http.NewRequest(
		http.MethodGet,
		gorpx.URL+"/api/test",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Connection", "X-Request-ID")
	req.Header.Set("X-Request-ID", "client-provided-id")

	resp, err := gorpx.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	responseID := resp.Header.Get("X-Request-ID")

	if responseID == "" {
		t.Fatal("response is missing X-Request-ID")
	}

	if responseID == "client-provided-id" {
		t.Fatal("client-provided request ID was trusted")
	}

	if upstreamRequestID != responseID {
		t.Errorf(
			"upstream request ID = %q, response ID = %q",
			upstreamRequestID,
			responseID,
		)
	}
}

func TestIntegrationHealthCheckRecovery(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)

	backend := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				if !healthy.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
				return
			}

			_, _ = w.Write([]byte("backend response"))
		},
	))
	defer backend.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{backend.URL},
				HealthCheck: &config.HealthCheck{
					Path:     "/health",
					Interval: "250ms",
					Timeout:  "200ms",
				},
			},
		},
	}

	srv, runners, err := NewWithHealth(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if len(runners) != 1 {
		t.Fatalf("runners = %d, want 1", len(runners))
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)
		runners[0].Run(ctx)
	}()

	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("health scheduler did not stop")
		}
	}()

	client := gorpx.Client()
	client.Timeout = time.Second
	endpoint := gorpx.URL + "/api/test"

	// Initially the backend is available.
	waitForHealthRouting(t, client, endpoint, http.StatusOK, nil)

	// The health endpoint starts failing.
	healthy.Store(false)

	// Gorpx must exclude the unhealthy backend.
	waitForHealthRouting(t, client, endpoint, http.StatusServiceUnavailable, nil)

	// The backend becomes healthy again.
	healthy.Store(true)

	// Gorpx must automatically resume forwarding requests.
	waitForHealthRouting(t, client, endpoint, http.StatusOK, nil)
}

func TestIntegrationHealthAwareRoundRobin(t *testing.T) {
	var healthyA, healthyB atomic.Bool
	healthyA.Store(true)
	healthyB.Store(true)

	newBackend := func(name string, healthy *atomic.Bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/health" {
					if !healthy.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}

					w.WriteHeader(http.StatusOK)
					return
				}

				_, _ = w.Write([]byte(name))
			},
		))
	}

	backendA := newBackend("backend-a", &healthyA)
	defer backendA.Close()

	backendB := newBackend("backend-b", &healthyB)
	defer backendB.Close()

	cfg := config.Config{
		Server: config.Server{
			Address: "127.0.0.1:8080",
		},
		Routes: []config.Route{
			{
				Path:      "/api/",
				Upstreams: []string{backendA.URL, backendB.URL},
				HealthCheck: &config.HealthCheck{
					Path:     "/health",
					Interval: "250ms",
					Timeout:  "200ms",
				},
			},
		},
	}

	srv, runners, err := NewWithHealth(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if len(runners) != 1 {
		t.Fatalf("health runners = %d, want 1", len(runners))
	}

	gorpx := httptest.NewServer(srv.Handler)
	defer gorpx.Close()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)
		runners[0].Run(ctx)
	}()

	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("health scheduler did not stop")
		}
	}()

	client := gorpx.Client()
	client.Timeout = time.Second
	endpoint := gorpx.URL + "/api/test"

	bothBackends := map[string]int{"backend-a": 2, "backend-b": 2}

	// Both backends initially healthy.
	waitForHealthRouting(t, client, endpoint, http.StatusOK, bothBackends)

	// Backend B becomes unhealthy.
	healthyB.Store(false)
	waitForHealthRouting(t, client, endpoint, http.StatusOK, map[string]int{"backend-a": 4})

	// Backend A also becomes unhealthy.
	healthyA.Store(false)
	waitForHealthRouting(t, client, endpoint, http.StatusServiceUnavailable, nil)

	// Backend B recovers.
	healthyB.Store(true)
	waitForHealthRouting(t, client, endpoint, http.StatusOK, map[string]int{"backend-b": 4})

	// Backend A recovers.
	healthyA.Store(true)
	waitForHealthRouting(t, client, endpoint, http.StatusOK, bothBackends)
}

func waitForHealthRouting(
	t *testing.T,
	client *http.Client,
	endpoint string,
	wantStatus int,
	wantBackends map[string]int,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	requests := 0
	for _, count := range wantBackends {
		requests += count
	}

	var status int
	var err error
	var seen map[string]int
	for ctx.Err() == nil {
		seen = make(map[string]int)
		for range max(1, requests) {
			var body string
			status, body, err = backendResponse(ctx, client, endpoint)
			if err != nil || status != wantStatus {
				break
			}
			if requests > 0 {
				seen[body]++
			}
		}
		if err == nil && status == wantStatus && maps.Equal(seen, wantBackends) {
			return
		}

		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}

	t.Fatalf("routing at %q: got HTTP %d, backends %v, error %v; want HTTP %d, backends %v",
		endpoint, status, seen, err, wantStatus, wantBackends)
}

func backendResponse(
	ctx context.Context,
	client *http.Client,
	endpoint string,
) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func TestIntegrationGenerationResources(t *testing.T) {
	var probes atomic.Int32
	closed := make(chan struct{}, 2)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			probes.Add(1)
		}
		io.WriteString(w, r.URL.Path)
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	upstream.Start()
	t.Cleanup(upstream.Close)

	cfg := config.ApplyDefaults(config.Config{
		Server: config.Server{Address: ":8080"},
		Routes: []config.Route{
			{Path: "/a/", Upstreams: []string{upstream.URL}, HealthCheck: &config.HealthCheck{}},
			{Path: "/b/", Upstreams: []string{upstream.URL}},
		},
	})
	if err := config.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	app, _, _, err := newApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	gen := app.Handler.(*runtimeManager).current
	t.Cleanup(gen.CloseIdleConnections)
	if len(gen.routes.Runners) != 1 {
		t.Fatalf("got %d health runners, want 1", len(gen.routes.Runners))
	}
	for _, path := range []string{"/a/item", "/b/item"} {
		w := httptest.NewRecorder()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		gen.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		cancel()
		if w.Code != http.StatusOK || w.Body.String() != path || w.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s: status %d, body %q, headers %v", path, w.Code, w.Body.String(), w.Header())
		}
	}
	if probes.Load() != 0 {
		t.Fatal("health probes ran before the caller started the runner")
	}
	if len(closed) != 0 {
		t.Fatal("upstream connection closed before cleanup")
	}

	gen.CloseIdleConnections()
	deadline := time.After(3 * time.Second)
	for i := range 2 {
		select {
		case <-closed:
		case <-deadline:
			t.Fatalf("closed %d of 2 upstream connections", i)
		}
	}
}

func TestIntegrationGenerationStream(t *testing.T) {
	release := make(chan struct{})
	firstProbe := make(chan struct{})
	firstStopped := make(chan struct{})
	secondProbe := make(chan struct{})
	secondStopped := make(chan struct{})
	probe := func(r *http.Request, started, stopped chan struct{}) {
		close(started)
		<-r.Context().Done()
		close(stopped)
	}
	waitFor := func(event <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-event:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			probe(r, firstProbe, firstStopped)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "first\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-release:
			io.WriteString(w, "last\n")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(first.Close)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			probe(r, secondProbe, secondStopped)
			return
		}
		io.WriteString(w, "replacement")
	}))
	t.Cleanup(second.Close)

	cfg := config.ApplyDefaults(config.Config{
		Server: config.Server{Address: ":8080", Metrics: &config.Metrics{}},
		Routes: []config.Route{{Path: "/api/", Upstreams: []string{first.URL}, HealthCheck: &config.HealthCheck{Interval: "1m", Timeout: "1m"}}},
	})
	srv, runners, collector, err := newApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	manager := StartRuntime(srv, runners)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		manager.BeginShutdown()
		if err := manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		waitFor(secondStopped, "replacement probe to stop")
	})
	waitFor(firstProbe, "initial probe")
	old := manager.current

	app := httptest.NewServer(srv.Handler)
	t.Cleanup(app.Close)
	client := app.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Get(app.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, len("first\n"))
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "first\n" {
		t.Fatalf("first chunk = %q, error %v", buf, err)
	}

	path := reloadFile(t, "server: {address: ':8080', metrics: {}}\nroutes: [{path: /api/, upstreams: ['"+second.URL+"'], health_check: {interval: 1m, timeout: 1m}}]")
	replacement, err := config.LoadForReload(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Reload(t.Context(), replacement); err != nil {
		t.Fatal(err)
	}
	waitFor(firstStopped, "retired probe to stop while streaming")
	waitFor(secondProbe, "replacement probe")
	if manager.current == old || metricInFlight(t, collector) != 1 {
		t.Fatal("lost streaming request at publication")
	}

	newer, err := client.Get(app.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(newer.Body)
	newer.Body.Close()
	if err != nil || newer.StatusCode != 200 || string(body) != "replacement" || newer.Header.Get("X-Request-ID") == "" {
		t.Fatalf("new response = %d %q, error %v", newer.StatusCode, body, err)
	}
	close(release)
	tail, err := io.ReadAll(resp.Body)
	if err != nil || string(tail) != "last\n" {
		t.Fatalf("stream tail = %q, error %v", tail, err)
	}
	drained := make(chan struct{})
	go func() { manager.retiring.Wait(); close(drained) }()
	waitFor(drained, "old generation cleanup")
	if got := metricInFlight(t, collector); got != 0 {
		t.Fatalf("in flight = %v, want 0", got)
	}
}

func TestIntegrationGenerationKeepAlive(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "item"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	srv, _, collector, err := newApplication(config.ApplyDefaults(config.Config{
		Server: config.Server{Address: ":8080", Metrics: &config.Metrics{}},
		Routes: []config.Route{{Path: "/before/", Root: root}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	manager := srv.Handler.(*runtimeManager)
	app := httptest.NewServer(srv.Handler)
	t.Cleanup(app.Close)
	client := app.Client()
	client.Timeout = 5 * time.Second
	get := func(want int, reused bool) {
		t.Helper()
		var gotReuse atomic.Bool
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { gotReuse.Store(info.Reused) }}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), "GET", app.URL+"/after/item", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || gotReuse.Load() != reused || (want == 200 && string(data) != "new") {
			t.Fatalf("status %d, body %q, reused %t, error %v", resp.StatusCode, data, gotReuse.Load(), err)
		}
	}
	get(404, false)
	path := reloadFile(t, "server: {address: ':8080', metrics: {}}\nroutes: [{path: /after/, root: '"+root+"'}]")
	next, err := prepareFromFile(manager.current, path)
	if err != nil {
		t.Fatal(err)
	}
	manager.publish(next)
	get(200, true)
	families, err := collector.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var requests float64
	for _, family := range families {
		if family.GetName() == "gorpx_http_requests_total" {
			for _, sample := range family.GetMetric() {
				requests += sample.GetCounter().GetValue()
			}
		}
	}
	if requests != 2 {
		t.Fatalf("total requests = %v, want 2", requests)
	}
}
