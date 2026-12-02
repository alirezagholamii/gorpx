package middleware

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func rateLimitRequest(handler http.Handler, peer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/", nil)
	req.RemoteAddr = peer
	req.Header.Set("Forwarded", "for=203.0.113.1")
	req.Header.Set("X-Forwarded-For", "203.0.113.2")
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	return resp
}

func TestRateLimitBurstAndRefill(t *testing.T) {
	now := time.Unix(0, 0)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handler := rateLimit(next, 3, 2, 4, func() time.Time { return now })
	tests := []struct {
		name    string
		peer    string
		elapsed time.Duration
		status  int
	}{
		{name: "first token", peer: "192.0.2.1:9001", status: 204},
		{name: "second token on another connection", peer: "192.0.2.1:9002", status: 204},
		{name: "mapped IPv6 shares budget", peer: "[::ffff:192.0.2.1]:9003", status: 429},
		{name: "separate IPv6 budget with same forwarding headers", peer: "[2001:db8::1]:9004", status: 204},
		{name: "expanded and scoped IPv6 uses the same budget", peer: "[2001:0db8:0:0:0:0:0:1%en0]:9005", status: 204},
		{name: "changing the IPv6 zone adds no tokens", peer: "[2001:db8::1%en1]:9006", status: 429},
		{name: "just before one token", peer: "192.0.2.1:9001", elapsed: 333_333_333 * time.Nanosecond, status: 429},
		{name: "one token after a nanosecond", peer: "192.0.2.1:9001", elapsed: time.Nanosecond, status: 204},
		{name: "no extra token", peer: "192.0.2.1:9001", status: 429},
		{name: "long idle restores burst", peer: "192.0.2.1:9001", elapsed: time.Hour, status: 204},
		{name: "second token after idle", peer: "192.0.2.1:9001", status: 204},
		{name: "balance stays capped", peer: "192.0.2.1:9001", status: 429},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now = now.Add(tt.elapsed)
			resp := rateLimitRequest(handler, tt.peer)
			if resp.Code != tt.status {
				t.Fatalf("status = %d, want %d", resp.Code, tt.status)
			}
			if tt.status == http.StatusTooManyRequests {
				if got := resp.Header().Get("Retry-After"); got != "1" {
					t.Errorf("Retry-After = %q, want 1", got)
				}
				if got := resp.Header().Get("Cache-Control"); got != "no-store" {
					t.Errorf("Cache-Control = %q, want no-store", got)
				}
				if got := resp.Body.String(); got != "Too Many Requests\n" {
					t.Errorf("body = %q, want a generic rate limit error", got)
				}
			}
		})
	}
}

func TestRateLimitClientCapacity(t *testing.T) {
	now := time.Unix(0, 0)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handler := rateLimit(next, 1, 1, 2, func() time.Time { return now })
	tests := []struct {
		name    string
		peer    string
		elapsed time.Duration
		status  int
	}{
		{name: "malformed peer", peer: "unknown", status: 503},
		{name: "first slot", peer: "192.0.2.1:9001", status: 204},
		{name: "second slot", peer: "192.0.2.2:9002", elapsed: time.Nanosecond, status: 204},
		{name: "full table", peer: "192.0.2.3:9003", status: 503},
		{name: "new client cannot evict a depleted bucket", peer: "192.0.2.1:9001", status: 429},
		{name: "denied request does not delay reclamation", peer: "192.0.2.1:9001", elapsed: time.Second - 2*time.Nanosecond, status: 429},
		{name: "still full just before refill", peer: "192.0.2.3:9003", status: 503},
		{name: "reuse fully refilled entry", peer: "192.0.2.3:9003", elapsed: time.Nanosecond, status: 204},
		{name: "only one slot reclaimed", peer: "192.0.2.2:9002", status: 429},
		{name: "tracked clients can still refill while full", peer: "192.0.2.2:9002", elapsed: time.Nanosecond, status: 204},
		{name: "new clients still see the cap", peer: "192.0.2.1:9001", status: 503},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now = now.Add(tt.elapsed)
			resp := rateLimitRequest(handler, tt.peer)
			if resp.Code != tt.status {
				t.Fatalf("status = %d, want %d", resp.Code, tt.status)
			}
			if tt.status == http.StatusServiceUnavailable {
				if resp.Header().Get("Retry-After") != "" || resp.Body.String() != "Service Unavailable\n" {
					t.Errorf("unexpected availability error: headers %v, body %q", resp.Header(), resp.Body)
				}
			}
		})
	}
}

func TestRateLimitConcurrentAdmission(t *testing.T) {
	const burst = 8
	var admitted atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admitted.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	handler := rateLimit(next, 1, burst, 1, func() time.Time { return time.Unix(0, 0) })

	const requests = 64
	var workers sync.WaitGroup
	start := make(chan struct{})
	statuses := make(chan int, requests)
	for range requests {
		workers.Go(func() {
			<-start
			statuses <- rateLimitRequest(handler, "[2001:db8::1]:9001").Code
		})
	}
	close(start)
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for admission decisions")
	}
	close(statuses)

	var rejected int
	for status := range statuses {
		switch status {
		case http.StatusTooManyRequests:
			rejected++
		case http.StatusNoContent:
		default:
			t.Errorf("unexpected status %d", status)
		}
	}
	if got := admitted.Load(); got != burst || rejected != requests-burst {
		t.Errorf("admitted %d and rejected %d, want %d and %d", got, rejected, burst, requests-burst)
	}
}
