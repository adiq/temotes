package httpx

import (
	"errors"
	"hash/maphash"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// RateLimitConfig configures NewRateLimiter.
type RateLimitConfig struct {
	// Max requests allowed per Window per key. Must be >= 1.
	Max int
	// Window is the fixed window length, started by a key's first request
	// (like the v1 Fiber limiter). Must be > 0.
	Window time.Duration
	// Skip, when non-nil and true, bypasses limiting entirely: no counting
	// and no X-RateLimit-* headers (health endpoints, CORS preflights).
	Skip func(*http.Request) bool
	// Key maps a request to its bucket. Default: ClientKey (resolved client
	// IP, IPv6 grouped by /64).
	Key func(*http.Request) string
	// Now is the clock. Default: time.Now.
	Now func() time.Time
	// MaxKeys bounds the number of tracked clients (memory). When full,
	// expired entries are swept and, failing that, an arbitrary entry is
	// evicted (that client's count restarts). Default: 1<<18.
	MaxKeys int
}

// RateLimiter is an in-memory, sharded, fixed-window limiter. Idle clients
// are swept lazily (each shard at most once per Window), so it needs no
// background goroutine and holds at most the clients seen in roughly the
// last two windows, capped by MaxKeys.
type RateLimiter struct {
	max     int
	window  time.Duration
	skip    func(*http.Request) bool
	key     func(*http.Request) string
	now     func() time.Time
	perCap  int
	seed    maphash.Seed
	shards  [rlShards]rlShard
	limitHd string
}

const rlShards = 64

type rlShard struct {
	mu        sync.Mutex
	m         map[string]rlEntry
	nextSweep time.Time
}

type rlEntry struct {
	hits  int
	reset time.Time // end of the current window
}

// Decision is the outcome of one Allow call.
type Decision struct {
	Allowed bool
	Limit   int
	// Remaining requests in the window (never negative).
	Remaining int
	// Reset is the time until the window ends, rounded UP to whole seconds
	// as sent in X-RateLimit-Reset / Retry-After (always >= 1s).
	Reset time.Duration
}

// NewRateLimiter validates cfg and returns a limiter.
func NewRateLimiter(cfg RateLimitConfig) (*RateLimiter, error) {
	if cfg.Max < 1 {
		return nil, errors.New("httpx: rate limit Max must be >= 1")
	}
	if cfg.Window <= 0 {
		return nil, errors.New("httpx: rate limit Window must be > 0")
	}
	if cfg.Key == nil {
		cfg.Key = ClientKey
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = 1 << 18
	}
	rl := &RateLimiter{
		max:     cfg.Max,
		window:  cfg.Window,
		skip:    cfg.Skip,
		key:     cfg.Key,
		now:     cfg.Now,
		perCap:  max(1, cfg.MaxKeys/rlShards),
		seed:    maphash.MakeSeed(),
		limitHd: strconv.Itoa(cfg.Max),
	}
	for i := range rl.shards {
		rl.shards[i].m = make(map[string]rlEntry)
	}
	return rl, nil
}

// Allow counts one request for key and reports the decision. Rejected
// requests are counted too (as in v1); it does not matter for a fixed
// window since the count resets at the window end regardless.
func (rl *RateLimiter) Allow(key string) Decision {
	now := rl.now()
	s := &rl.shards[maphash.String(rl.seed, key)%rlShards]

	s.mu.Lock()
	if !now.Before(s.nextSweep) {
		s.sweep(now)
		s.nextSweep = now.Add(rl.window)
	}
	e, ok := s.m[key]
	if !ok || !now.Before(e.reset) {
		if !ok && len(s.m) >= rl.perCap {
			s.sweep(now)
			for k := range s.m {
				if len(s.m) < rl.perCap {
					break
				}
				delete(s.m, k)
			}
		}
		e = rlEntry{reset: now.Add(rl.window)}
	}
	e.hits++
	s.m[key] = e
	s.mu.Unlock()

	remaining := rl.max - e.hits
	reset := e.reset.Sub(now)
	reset = (reset + time.Second - 1).Truncate(time.Second)
	if reset < time.Second {
		reset = time.Second
	}
	return Decision{
		Allowed:   remaining >= 0,
		Limit:     rl.max,
		Remaining: max(0, remaining),
		Reset:     reset,
	}
}

func (s *rlShard) sweep(now time.Time) {
	for k, e := range s.m {
		if !now.Before(e.reset) {
			delete(s.m, k)
		}
	}
}

// Len returns the number of tracked keys (for tests and metrics).
func (rl *RateLimiter) Len() int {
	n := 0
	for i := range rl.shards {
		s := &rl.shards[i]
		s.mu.Lock()
		n += len(s.m)
		s.mu.Unlock()
	}
	return n
}

var rateLimitBody = []byte(`{"error":"Rate limit reached"}`)

// Middleware enforces the limit. Every non-skipped response carries
// X-RateLimit-Limit, X-RateLimit-Remaining and X-RateLimit-Reset (seconds
// until the window resets); a limited request gets 429, Retry-After and the
// body {"error":"Rate limit reached"} without reaching next.
func (rl *RateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rl.skip != nil && rl.skip(r) {
			next.ServeHTTP(w, r)
			return
		}
		d := rl.Allow(rl.key(r))
		reset := strconv.FormatInt(int64(d.Reset/time.Second), 10)
		h := w.Header()
		h.Set("X-RateLimit-Limit", rl.limitHd)
		h.Set("X-RateLimit-Remaining", strconv.Itoa(d.Remaining))
		h.Set("X-RateLimit-Reset", reset)
		if !d.Allowed {
			h.Set("Retry-After", reset)
			h.Set("Cache-Control", "no-store")
			writeRaw(w, http.StatusTooManyRequests, rateLimitBody)
			return
		}
		next.ServeHTTP(w, r)
	})
}
