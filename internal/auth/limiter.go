package auth

import (
	"sync"
	"time"
)

// Limiter is an in-process token bucket per key (no Redis in v1). Used for
// sign-in attempts per IP and per email (TECH_SPEC §4.1).
type Limiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	buckets map[string]*bucket
	now     func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewLimiter allows n events per period per key.
func NewLimiter(n int, period time.Duration) *Limiter {
	return &Limiter{
		rate:    float64(n) / period.Seconds(),
		burst:   float64(n),
		buckets: map[string]*bucket{},
		now:     time.Now,
	}
}

// Allow takes a token for key, reporting whether one was available.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) > 100_000 {
			l.gc(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// gc drops full buckets; called with the lock held.
func (l *Limiter) gc(now time.Time) {
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.buckets, k)
		}
	}
}
