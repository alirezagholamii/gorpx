package middleware

import (
	"container/list"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

// One token is a billion units, so each nanosecond earns exactly
// requestsPerSecond units. This keeps admission and Retry-After rounding exact.
const tokenUnits = int64(time.Second)

type clientBucket struct {
	ip           netip.Addr
	balance      int64
	lastAdmitted time.Time
}

// RateLimiter shares a bounded client table across handlers with the same policy.
type RateLimiter struct {
	mu          sync.Mutex
	clients     map[netip.Addr]*list.Element
	byAdmission list.List // Oldest admission first. Rejections leave the order unchanged.
	now         func() time.Time
	rate        int64
	capacity    int64
	refillTime  time.Duration
	maxClients  int
}

// RateLimit limits requests by TCP peer address. The settings must be validated
// before construction.
func RateLimit(next http.Handler, requestsPerSecond, burst, maxClients int) http.Handler {
	return rateLimit(next, requestsPerSecond, burst, maxClients, time.Now)
}

func rateLimit(next http.Handler, requestsPerSecond, burst, maxClients int, now func() time.Time) http.Handler {
	return newRateLimiter(requestsPerSecond, burst, maxClients, now).Wrap(next)
}

// NewRateLimiter expects validated settings.
func NewRateLimiter(requestsPerSecond, burst, maxClients int) *RateLimiter {
	return newRateLimiter(requestsPerSecond, burst, maxClients, time.Now)
}

func newRateLimiter(requestsPerSecond, burst, maxClients int, now func() time.Time) *RateLimiter {
	capacity := int64(burst) * tokenUnits
	rate := int64(requestsPerSecond)
	return &RateLimiter{
		clients:    make(map[netip.Addr]*list.Element),
		now:        now,
		rate:       rate,
		capacity:   capacity,
		refillTime: time.Duration(ceilDiv(capacity, rate)),
		maxClients: maxClients,
	}
}

// Matches reads only immutable policy fields.
func (l *RateLimiter) Matches(requestsPerSecond, burst, maxClients int) bool {
	return l.rate == int64(requestsPerSecond) && l.capacity == int64(burst)*tokenUnits && l.maxClients == maxClients
}

func (limiter *RateLimiter) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
			return
		}

		status, retryAfter := limiter.admit(peer.Addr().Unmap().WithZone(""))
		switch status {
		case http.StatusTooManyRequests:
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
			http.Error(w, "Too Many Requests", status)
		case http.StatusServiceUnavailable:
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Service Unavailable", status)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func (l *RateLimiter) admit(ip netip.Addr) (status int, retryAfter int64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	entry := l.clients[ip]
	if entry == nil {
		if len(l.clients) == l.maxClients {
			oldest := l.byAdmission.Front()
			bucket := oldest.Value.(clientBucket)
			if now.Sub(bucket.lastAdmitted) < l.refillTime {
				return http.StatusServiceUnavailable, 0
			}
			delete(l.clients, bucket.ip)
			entry = oldest
		} else {
			entry = l.byAdmission.PushBack(clientBucket{})
		}
		l.clients[ip] = entry
		entry.Value = clientBucket{ip: ip, balance: l.capacity - tokenUnits, lastAdmitted: now}
		l.byAdmission.MoveToBack(entry)
		return 0, 0
	}

	bucket := entry.Value.(clientBucket)
	elapsed := int64(now.Sub(bucket.lastAdmitted))
	missing := l.capacity - bucket.balance
	// Check for a full refill before multiplying to keep the product in range.
	if elapsed >= ceilDiv(missing, l.rate) {
		bucket.balance = l.capacity
	} else {
		bucket.balance += elapsed * l.rate
	}
	if bucket.balance < tokenUnits {
		wait := ceilDiv(tokenUnits-bucket.balance, l.rate)
		return http.StatusTooManyRequests, ceilDiv(wait, tokenUnits)
	}

	bucket.balance -= tokenUnits
	bucket.lastAdmitted = now
	entry.Value = bucket
	l.byAdmission.MoveToBack(entry)
	return 0, 0
}

// ceilDiv rounds up without overflowing when both arguments are positive.
func ceilDiv(value, divisor int64) int64 {
	return 1 + (value-1)/divisor
}
