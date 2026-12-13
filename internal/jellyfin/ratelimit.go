package jellyfin

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	authRateLimitMax     = 15
	authRateLimitMaxKeys = 1024
	authRateLimitWindow  = 5 * time.Minute
)

// authRateLimiter is a bounded in-memory sliding-window limiter. The map never
// holds more than maxKeys buckets so an IP-spoofing flood cannot grow memory.
type authRateLimiter struct {
	mu      sync.Mutex
	entries map[string]*authAttempts
	window  time.Duration
	max     int
	maxKeys int
}

type authAttempts struct {
	times []time.Time
}

func newAuthRateLimiter() *authRateLimiter {
	return &authRateLimiter{
		entries: make(map[string]*authAttempts),
		window:  authRateLimitWindow,
		max:     authRateLimitMax,
		maxKeys: authRateLimitMaxKeys,
	}
}

// allow records one attempt for ip and reports whether it fits the window; when
// it does not, retryAfter tells the caller how long to wait.
func (l *authRateLimiter) allow(ip string, now time.Time) (bool, time.Duration) {
	if ip == "" {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, ok := l.entries[ip]
	if !ok {
		l.evictLocked(now)
		bucket = &authAttempts{}
		l.entries[ip] = bucket
	}
	cutoff := now.Add(-l.window)
	kept := bucket.times[:0]
	for _, t := range bucket.times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	bucket.times = kept
	if len(bucket.times) >= l.max {
		retry := bucket.times[0].Add(l.window).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	bucket.times = append(bucket.times, now)
	return true, 0
}

// reset forgets an IP after a successful login so normal use is never penalized.
func (l *authRateLimiter) reset(ip string) {
	l.mu.Lock()
	delete(l.entries, ip)
	l.mu.Unlock()
}

func (l *authRateLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// evictLocked frees room before a new bucket is inserted: expired buckets go
// first, then the least recently used one.
func (l *authRateLimiter) evictLocked(now time.Time) {
	if len(l.entries) < l.maxKeys {
		return
	}
	cutoff := now.Add(-l.window)
	for k, b := range l.entries {
		if len(b.times) == 0 || !b.times[len(b.times)-1].After(cutoff) {
			delete(l.entries, k)
		}
	}
	for len(l.entries) >= l.maxKeys {
		var oldestKey string
		var oldest time.Time
		for k, b := range l.entries {
			var last time.Time
			if len(b.times) > 0 {
				last = b.times[len(b.times)-1]
			}
			if oldestKey == "" || last.Before(oldest) {
				oldestKey, oldest = k, last
			}
		}
		delete(l.entries, oldestKey)
	}
}

// requestClientIP extracts the caller address from the reverse proxy headers this
// deployment sets. It deliberately does not decide whether those headers may be
// believed: callers go through Handler.clientIP, which honors them only for a
// trusted direct peer.
func requestClientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
