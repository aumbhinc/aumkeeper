package handlers

import (
	"context"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// RateLimitStore keeps rate-limit counts that every app machine shares
// (repository.RateLimitStore). Hit records one event for key in the
// current window and returns the window's count so far.
type RateLimitStore interface {
	Hit(ctx context.Context, key string, window time.Duration) (int, error)
}

// RateLimiter allows at most Limit events per key within Window. With a
// store (WithStore) the counts are shared by every app machine, in fixed
// windows; without one, or while the store is failing, it counts in this
// machine's memory with a sliding window.
type RateLimiter struct {
	Limit  int
	Window time.Duration
	now    func() time.Time

	store RateLimitStore
	name  string

	mu     sync.Mutex
	events map[string][]time.Time
}

func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{Limit: limit, Window: window, now: time.Now, events: map[string][]time.Time{}}
}

// WithStore shares this limiter's counts through store. name keeps its keys
// apart from other limiters' (for example "signin").
func (l *RateLimiter) WithStore(store RateLimitStore, name string) *RateLimiter {
	if l != nil {
		l.store, l.name = store, name
	}
	return l
}

// storeTimeout bounds how long a request waits on the shared store before
// falling back to this machine's own count.
const storeTimeout = time.Second

// Allow records an event for key and reports whether it is within the limit.
func (l *RateLimiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	if l.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
		hits, err := l.store.Hit(ctx, l.name+":"+key, l.Window)
		cancel()
		if err == nil {
			return hits <= l.Limit
		}
		log.Printf("⚠️ rate limit %s: shared store unavailable, counting locally: %v", l.name, err)
	}
	return l.allowLocal(key)
}

func (l *RateLimiter) allowLocal(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	cutoff := now.Add(-l.Window)

	// Drop expired events for this key; occasionally sweep all keys so
	// the map cannot grow without bound.
	kept := l.events[key][:0]
	for _, t := range l.events[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(l.events) > 10000 {
		for k, ts := range l.events {
			if len(ts) == 0 || !ts[len(ts)-1].After(cutoff) {
				delete(l.events, k)
			}
		}
	}

	if len(kept) >= l.Limit {
		l.events[key] = kept
		return false
	}
	l.events[key] = append(kept, now)
	return true
}

// clientIP returns the visitor's IP. On Fly the proxy sets Fly-Client-IP;
// elsewhere the TCP peer address is used. X-Forwarded-For is not trusted
// because clients can set it.
func clientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("Fly-Client-IP")); ip != "" {
		return ip
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
