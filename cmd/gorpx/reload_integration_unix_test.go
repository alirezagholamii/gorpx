//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Run the real CLI in an isolated process so the test owns the signal handlers.
func TestCLIConfigurationReload(t *testing.T) {
	if path := os.Getenv("GORPX_TEST_RELOAD_PATH"); path != "" {
		flag.CommandLine = flag.NewFlagSet("gorpx", flag.ExitOnError)
		os.Args = []string{"gorpx", "-config", path}
		main()
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	finishStream := make(chan struct{})
	original := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: first\n\n")
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
			select {
			case <-finishStream:
				io.WriteString(w, "data: last\n\n")
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return
		}
		if r.Header.Get("Upgrade") != "echo" {
			io.WriteString(w, "original")
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		conn.SetDeadline(deadline)
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
		io.Copy(conn, rw)
	}))
	defer original.Close()
	replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "replacement")
	}))
	defer replacement.Close()

	app, metrics := reloadAddresses(t)
	path := filepath.Join(t.TempDir(), "gorpx.yaml")
	yaml := func(upstream string) string {
		return fmt.Sprintf("server: {address: %q, metrics: {address: %q}}\nroutes: [{path: /api/, upstreams: [%q]}]\n", app, metrics, upstream)
	}
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(yaml(original.URL))
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCLIConfigurationReload$")
	child.Env = append(os.Environ(), "GORPX_TEST_RELOAD_PATH="+path)
	var stderr bytes.Buffer
	child.Stderr = &stderr
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			child.Process.Kill()
			child.Wait()
		}
		if stderr.Len() != 0 {
			t.Errorf("CLI stderr: %s", stderr.String())
		}
	}()
	logs := bufio.NewScanner(stdout)
	wait := func(message string) {
		t.Helper()
		for logs.Scan() {
			var event struct{ Msg string }
			if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
				t.Fatal(err)
			}
			if event.Msg == message {
				return
			}
			if event.Msg == "configuration reload rejected" || event.Msg == "configuration reload activated" {
				t.Fatalf("expected %q, got %s", message, logs.Text())
			}
		}
		t.Fatalf("CLI ended waiting for %q: %v", message, logs.Err())
	}
	wait("Gorpx metrics listening")
	reload := func(data, event string) {
		t.Helper()
		write(data)
		if err := child.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		wait(event)
	}

	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	get := func(endpoint string) string {
		t.Helper()
		resp, err := client.Get("http://" + endpoint)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("GET %s: %d, %v", endpoint, resp.StatusCode, err)
		}
		return string(data)
	}
	scrape := func(success, failure, requests int) float64 {
		t.Helper()
		body := get(metrics + "/metrics")
		for _, sample := range []string{
			fmt.Sprintf(`gorpx_config_reloads_total{result="success"} %d`, success),
			fmt.Sprintf(`gorpx_config_reloads_total{result="failure"} %d`, failure),
			fmt.Sprintf(`gorpx_http_requests_total{method="GET",route="/api/",status="200"} %d`, requests),
		} {
			if !strings.Contains(body, sample+"\n") {
				t.Fatalf("missing %s in %s", sample, body)
			}
		}
		for line := range strings.Lines(body) {
			if value, ok := strings.CutPrefix(line, "gorpx_config_last_reload_success_timestamp_seconds "); ok {
				timestamp, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil {
					t.Fatal(err)
				}
				return timestamp
			}
		}
		t.Fatal("no reload timestamp")
		return 0
	}
	if got := get(app + "/api/"); got != "original" {
		t.Fatal(got)
	}
	if scrape(0, 0, 1) != 0 {
		t.Fatal("startup counted as a reload")
	}

	conn, err := net.DialTimeout("tcp", app, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "GET /api/ HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n", app); err != nil {
		t.Fatal(err)
	}
	stream := bufio.NewReader(conn)
	resp, err := http.ReadResponse(stream, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 101 {
		t.Fatalf("upgrade status %d", resp.StatusCode)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+app+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	events, err := (&http.Client{Transport: client.Transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	first := make([]byte, len("data: first\n\n"))
	if _, err := io.ReadFull(events.Body, first); err != nil || string(first) != "data: first\n\n" {
		t.Fatalf("first event %q, error %v", first, err)
	}

	reload("server: [", "configuration reload rejected")
	if got := get(app + "/api/"); got != "original" {
		t.Fatal(got)
	}
	reload(yaml(replacement.URL), "configuration reload activated")
	if got := get(app + "/api/"); got != "replacement" {
		t.Fatal(got)
	}
	stamp := scrape(1, 1, 3)
	if stamp <= 0 {
		t.Fatal("successful reload did not update timestamp")
	}
	reload(strings.Replace(yaml(original.URL), "server: {", "server: {idle_timeout: 2s, ", 1), "configuration reload rejected")
	if got := get(app + "/api/"); got != "replacement" {
		t.Fatal(got)
	}
	if scrape(1, 2, 4) != stamp {
		t.Fatal("rejection changed last success")
	}
	reload(yaml(original.URL), "configuration reload activated")
	if got := get(app + "/api/"); got != "original" {
		t.Fatal(got)
	}
	scrape(2, 2, 5)
	close(finishStream)
	if tail, err := io.ReadAll(events.Body); err != nil || string(tail) != "data: last\n\n" {
		t.Fatalf("stream after reload %q, error %v", tail, err)
	}
	scrape(2, 2, 6)
	if _, err := io.WriteString(conn, "still connected\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := stream.ReadString('\n'); err != nil || line != "still connected\n" {
		t.Fatalf("upgrade after reload: %q, %v", line, err)
	}
	if err := child.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	wait("Shutting down Gorpx...")
	if _, err := io.WriteString(conn, "draining\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := stream.ReadString('\n'); err != nil || line != "draining\n" {
		t.Fatalf("retired upgrade during shutdown: %q, %v", line, err)
	}
	conn.Close()
	wait("Gorpx stopped")
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
}

func reloadAddresses(t *testing.T) (string, string) {
	t.Helper()
	listen := func() net.Listener {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	app := listen()
	defer app.Close()
	management := listen()
	defer management.Close()
	return app.Addr().String(), management.Addr().String()
}
