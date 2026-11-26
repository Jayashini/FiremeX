package api

import (
	"sync"
	"time"
)

type rateBucket struct {
	count   int
	resetAt time.Time
}

// RateLimiter enforces fixed-window per-key request limits with bounded memory.
type RateLimiter struct {
	mu          sync.Mutex
	limit       int
	window      time.Duration
	buckets     map[string]*rateBucket
	lastCleanup time.Time
}

// NewRateLimiter creates a RateLimiter allowing up to limit requests per window.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	if limit < 1 {
		limit = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &RateLimiter{
		limit:   limit,
		window:  window,
		buckets: make(map[string]*rateBucket),
	}
}

// Allow consumes one token for key at time now. If denied, retryAfter indicates
// how long the caller should wait before retrying.
func (rl *RateLimiter) Allow(key string, now time.Time) (allowed bool, retryAfter time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if rl.lastCleanup.IsZero() || now.Sub(rl.lastCleanup) >= rl.window {
		for k, b := range rl.buckets {
			if !now.Before(b.resetAt) {
				delete(rl.buckets, k)
			}
		}
		rl.lastCleanup = now
	}

	b, ok := rl.buckets[key]
	if !ok || !now.Before(b.resetAt) {
		rl.buckets[key] = &rateBucket{
			count:   1,
			resetAt: now.Add(rl.window),
		}
		return true, 0
	}

	if b.count >= rl.limit {
		retry := b.resetAt.Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}

	b.count++
	return true, 0
}
