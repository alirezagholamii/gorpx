package middleware

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"
)

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) WriteHeader(status int) {
	// Informational responses don't finalise the status,
	// except 101 Switching Protocols.
	if status >= 100 && status < 200 && status != 101 {
		w.ResponseWriter.WriteHeader(status)
		return
	}

	// Record only the first final status.
	if w.status != 0 {
		return
	}

	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}

	return w.ResponseWriter.Write(data)
}

func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func Logging(next http.Handler, logger *slog.Logger) http.Handler {
	return LoggingWithMetrics(next, logger, nil)
}

type RequestMetrics interface {
	RequestStarted()
	RequestFinished()
	ObserveRequest(route, method, status string, duration time.Duration)
}

type metricRouteKey struct{}

// WithMetricRoute records the label only when the selected handler runs.
func WithMetricRoute(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if label, ok := r.Context().Value(metricRouteKey{}).(*string); ok {
			*label = route
		}
		next.ServeHTTP(w, r)
	})
}

type observedResponseWriter struct {
	*responseWriter
	flushedBeforeHeader bool
	hijacked            bool
}

func (w *observedResponseWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err == nil && w.status == 0 {
		w.flushedBeforeHeader = true
	}
	return err
}

func (w *observedResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.hijacked = true
	}
	return conn, rw, err
}

func (w *observedResponseWriter) metricStatus(status int) string {
	if w.hijacked {
		return "hijacked"
	}
	if w.flushedBeforeHeader {
		return "200"
	}
	return strconv.Itoa(status)
}

func LoggingWithMetrics(next http.Handler, logger *slog.Logger, metrics RequestMetrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &responseWriter{
			ResponseWriter: w,
		}

		var aborted bool
		var observed *observedResponseWriter
		route := "unrouted"
		request := r
		var writer http.ResponseWriter = recorder
		if metrics != nil {
			metrics.RequestStarted()
			defer metrics.RequestFinished()
			observed = &observedResponseWriter{responseWriter: recorder}
			writer = observed
			request = r.WithContext(context.WithValue(r.Context(), metricRouteKey{}, &route))
		}

		defer func() {
			if recovered := recover(); recovered != nil {
				aborted = true

				defer func() {
					panic(recovered)
				}()
			}

			status := recorder.status
			if status == 0 {
				status = http.StatusOK
			}
			duration := time.Since(start)
			if observed != nil && !aborted {
				metrics.ObserveRequest(route, r.Method, observed.metricStatus(status), duration)
			}

			logger.Info(
				"http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", status,
				"duration_ms", duration.Milliseconds(),
				"client_ip", clientIP(r.RemoteAddr),
				"request_id", r.Header.Get("X-Request-ID"),
				"aborted", aborted,
			)
		}()

		next.ServeHTTP(writer, request)
	})
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}

	return host
}
