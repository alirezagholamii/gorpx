package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type requestMetricsRecorder struct {
	inFlight int
	statuses []string
}

func (m *requestMetricsRecorder) RequestStarted()  { m.inFlight++ }
func (m *requestMetricsRecorder) RequestFinished() { m.inFlight-- }
func (m *requestMetricsRecorder) ObserveRequest(_, _, status string, _ time.Duration) {
	m.statuses = append(m.statuses, status)
}

func TestLoggingWithMetrics(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	t.Run("flush commits implicit status", func(t *testing.T) {
		metrics := &requestMetricsRecorder{}
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusBadGateway)
		})
		w := httptest.NewRecorder()
		LoggingWithMetrics(handler, logger, metrics).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusOK || len(metrics.statuses) != 1 || metrics.statuses[0] != "200" {
			t.Fatalf("response status = %d, observed = %v, want 200", w.Code, metrics.statuses)
		}
	})
	t.Run("aborted requests unwind without a completion", func(t *testing.T) {
		metrics := &requestMetricsRecorder{}
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			panic(http.ErrAbortHandler)
		})
		func() {
			defer func() {
				if err := recover(); err != http.ErrAbortHandler {
					t.Errorf("panic = %v, want http.ErrAbortHandler", err)
				}
			}()
			LoggingWithMetrics(handler, logger, metrics).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		}()
		if metrics.inFlight != 0 || len(metrics.statuses) != 0 {
			t.Fatalf("in-flight = %d, completed = %v, want both empty", metrics.inFlight, metrics.statuses)
		}
	})
}

func TestLogging(t *testing.T) {
	var output bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&output, nil))

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("created"))
	})

	wrapped := Logging(handler, logger)

	req := httptest.NewRequest(http.MethodPost, "/api/items", nil)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Errorf("status = %d, want 201", rec.Code)
	}

	logOutput := output.String()

	for _, expected := range []string{
		`"method":"POST"`,
		`"path":"/api/items"`,
		`"status":201`,
		`"duration_ms":`,
	} {
		if !strings.Contains(logOutput, expected) {
			t.Errorf("log missing %q", expected)
		}
	}
}

func TestLoggingKeepsFirstStatus(t *testing.T) {
	var output bytes.Buffer

	logger := slog.New(
		slog.NewJSONHandler(&output, nil),
	)

	handler := http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			w.WriteHeader(http.StatusInternalServerError)
		},
	)

	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()

	Logging(handler, logger).ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}

	if !strings.Contains(output.String(), `"status":201`) {
		t.Errorf("incorrect status log: %s", output.String())
	}
}

func TestLoggingSupportsFlush(t *testing.T) {
	logger := slog.New(
		slog.NewJSONHandler(io.Discard, nil),
	)

	handler := http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("event: hello\n\n"))

			err := http.NewResponseController(w).Flush()
			if err != nil {
				t.Errorf("flush failed: %v", err)
			}
		},
	)

	req := httptest.NewRequest("GET", "/events", nil)
	rec := httptest.NewRecorder()

	Logging(handler, logger).ServeHTTP(rec, req)

	if !rec.Flushed {
		t.Error("response was not flushed")
	}

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestLoggingInformationalResponse(t *testing.T) {
	var output bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&output, nil))

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusOK)
	})

	server := httptest.NewServer(Logging(handler, logger))
	defer server.Close()

	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}

	if !strings.Contains(output.String(), `"status":200`) {
		t.Errorf("incorrect log: %s", output.String())
	}
}

func TestLoggingImplicitStatus(t *testing.T) {
	var output bytes.Buffer

	logger := slog.New(
		slog.NewJSONHandler(&output, nil),
	)

	handler := http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("Hello"))
		},
	)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	Logging(handler, logger).ServeHTTP(rec, req)

	if !strings.Contains(output.String(), `"status":200`) {
		t.Errorf("incorrect log: %s", output.String())
	}
}

func TestClientIP(t *testing.T) {
	tests := []struct {
		name       string
		remoteAddr string
		want       string
	}{
		{
			name:       "IPv4",
			remoteAddr: "192.168.1.10:54321",
			want:       "192.168.1.10",
		},
		{
			name:       "IPv6",
			remoteAddr: "[::1]:54321",
			want:       "::1",
		},
		{
			name:       "IPv6 full address",
			remoteAddr: "[2001:db8::1]:443",
			want:       "2001:db8::1",
		},
		{
			name:       "missing port",
			remoteAddr: "192.168.1.10",
			want:       "192.168.1.10",
		},
		{
			name:       "empty address",
			remoteAddr: "",
			want:       "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clientIP(tt.remoteAddr)

			if got != tt.want {
				t.Errorf(
					"clientIP(%q) = %q, want %q",
					tt.remoteAddr,
					got,
					tt.want,
				)
			}
		})
	}
}

func TestLoggingRequestID(t *testing.T) {
	var logs bytes.Buffer

	logger := slog.New(
		slog.NewJSONHandler(&logs, nil),
	)

	next := RequestID(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		},
	))

	handler := Logging(next, logger)

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	responseID := rec.Header().Get("X-Request-ID")
	if responseID == "" {
		t.Fatal("response missing request ID")
	}

	var entry struct {
		RequestID string `json:"request_id"`
		Status    int    `json:"status"`
		Method    string `json:"method"`
		Path      string `json:"path"`
	}

	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatalf("decode log: %v", err)
	}

	if entry.RequestID != responseID {
		t.Errorf(
			"logged request ID = %q, response ID = %q",
			entry.RequestID,
			responseID,
		)
	}

	if entry.Status != http.StatusOK {
		t.Errorf("logged status = %d, want 200", entry.Status)
	}

	if entry.Method != http.MethodGet {
		t.Errorf("logged method = %q, want GET", entry.Method)
	}

	if entry.Path != "/api/test" {
		t.Errorf("logged path = %q, want /api/test", entry.Path)
	}
}

func TestLoggingAbortedResponse(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	handler := Logging(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			panic(http.ErrAbortHandler)
		}),
		logger,
	)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	recorder := httptest.NewRecorder()

	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Errorf(
					"panic = %v, want http.ErrAbortHandler",
					recovered,
				)
			}
		}()

		handler.ServeHTTP(recorder, req)
	}()

	var entry struct {
		Status  int  `json:"status"`
		Aborted bool `json:"aborted"`
	}

	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}

	if entry.Status != http.StatusOK {
		t.Errorf("status = %d, want 200", entry.Status)
	}

	if !entry.Aborted {
		t.Error("expected aborted = true")
	}
}

func TestLoggingDefaultStatus(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	handler := Logging(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}),
		logger,
	)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	var entry struct {
		Status int `json:"status"`
	}

	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}

	if entry.Status != http.StatusOK {
		t.Errorf("status = %d, want 200", entry.Status)
	}
}
