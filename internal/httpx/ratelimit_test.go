package httpx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok"))
	})
}

func doReq(h http.Handler, remote, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.RemoteAddr = remote
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestRateLimitWindowAndHeaders(t *testing.T) {
	clk := newFakeClock()
	rl, err := NewRateLimiter(RateLimitConfig{Max: 3, Window: 10 * time.Second, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	h := rl.Middleware(okHandler())
	const ip = "198.51.100.1:5000"

	for i, wantRemaining := range []string{"2", "1", "0"} {
		rec := doReq(h, ip, "/")
		if rec.Code != 200 {
			t.Fatalf("req %d: status %d", i, rec.Code)
		}
		if got := rec.Header().Get("X-RateLimit-Limit"); got != "3" {
			t.Errorf("limit %q", got)
		}
		if got := rec.Header().Get("X-RateLimit-Remaining"); got != wantRemaining {
			t.Errorf("req %d remaining %q want %s", i, got, wantRemaining)
		}
		if got := rec.Header().Get("X-RateLimit-Reset"); got != "10" {
			t.Errorf("req %d reset %q", i, got)
		}
	}

	clk.Advance(2500 * time.Millisecond)
	rec := doReq(h, ip, "/")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("4th request status %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Rate limit reached"}` {
		t.Errorf("body %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("content-type %q", got)
	}
	// 7.5s left, rounded up.
	if got := rec.Header().Get("Retry-After"); got != "8" {
		t.Errorf("retry-after %q", got)
	}
	if got := rec.Header().Get("X-RateLimit-Reset"); got != "8" {
		t.Errorf("reset %q", got)
	}
	if got := rec.Header().Get("X-RateLimit-Remaining"); got != "0" {
		t.Errorf("remaining on 429 %q", got)
	}

	// Another client is unaffected.
	if rec := doReq(h, "198.51.100.2:1", "/"); rec.Code != 200 {
		t.Errorf("other client limited: %d", rec.Code)
	}

	// Window rolls over exactly at its end.
	clk.Advance(7499 * time.Millisecond)
	if rec := doReq(h, ip, "/"); rec.Code != 429 || rec.Header().Get("Retry-After") != "1" {
		t.Errorf("just before reset: %d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	clk.Advance(time.Millisecond)
	rec = doReq(h, ip, "/")
	if rec.Code != 200 || rec.Header().Get("X-RateLimit-Remaining") != "2" || rec.Header().Get("X-RateLimit-Reset") != "10" {
		t.Errorf("after reset: %d %v", rec.Code, rec.Header())
	}
}

func TestRateLimitSkip(t *testing.T) {
	clk := newFakeClock()
	rl, _ := NewRateLimiter(RateLimitConfig{
		Max: 1, Window: time.Minute, Now: clk.Now,
		Skip: func(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/health") },
	})
	h := rl.Middleware(okHandler())
	for i := 0; i < 5; i++ {
		rec := doReq(h, "192.0.2.1:1", "/healthz")
		if rec.Code != 200 || rec.Header().Get("X-RateLimit-Limit") != "" {
			t.Fatalf("skipped request limited or annotated: %d %v", rec.Code, rec.Header())
		}
	}
	if rec := doReq(h, "192.0.2.1:1", "/v1"); rec.Code != 200 {
		t.Fatalf("first counted request: %d", rec.Code)
	}
	if rec := doReq(h, "192.0.2.1:1", "/v1"); rec.Code != 429 {
		t.Fatalf("second counted request: %d", rec.Code)
	}
}

func TestRateLimitIPv6SharesSlash64(t *testing.T) {
	rl, _ := NewRateLimiter(RateLimitConfig{Max: 1, Window: time.Minute})
	h := ClientIP(ClientIPConfig{})(rl.Middleware(okHandler()))
	if rec := doReq(h, "[2001:db8:0:1::1]:1", "/"); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if rec := doReq(h, "[2001:db8:0:1::ffff]:1", "/"); rec.Code != 429 {
		t.Fatalf("same /64 not shared: %d", rec.Code)
	}
	if rec := doReq(h, "[2001:db8:0:2::1]:1", "/"); rec.Code != 200 {
		t.Fatalf("other /64 limited: %d", rec.Code)
	}
}

func TestRateLimitConfigValidation(t *testing.T) {
	if _, err := NewRateLimiter(RateLimitConfig{Max: 0, Window: time.Second}); err == nil {
		t.Error("Max 0 accepted")
	}
	if _, err := NewRateLimiter(RateLimitConfig{Max: 1}); err == nil {
		t.Error("zero window accepted")
	}
}

func TestRateLimitIdleEviction(t *testing.T) {
	clk := newFakeClock()
	rl, _ := NewRateLimiter(RateLimitConfig{Max: 5, Window: 10 * time.Second, Now: clk.Now})
	for i := 0; i < 1000; i++ {
		rl.Allow(fmt.Sprintf("client-%d", i))
	}
	if n := rl.Len(); n != 1000 {
		t.Fatalf("len %d", n)
	}
	clk.Advance(10 * time.Second)
	// Touch every shard once; each sweep drops its expired entries.
	for i := 0; i < 5000; i++ {
		rl.Allow(fmt.Sprintf("new-%d", i))
	}
	if n := rl.Len(); n != 5000 {
		t.Fatalf("after sweep len %d, want 5000 (old clients evicted)", n)
	}
}

func TestRateLimitMaxKeysBound(t *testing.T) {
	clk := newFakeClock()
	rl, _ := NewRateLimiter(RateLimitConfig{Max: 5, Window: time.Hour, Now: clk.Now, MaxKeys: 640})
	for i := 0; i < 100_000; i++ {
		rl.Allow(fmt.Sprintf("c%d", i))
	}
	if n := rl.Len(); n > 640 {
		t.Fatalf("len %d exceeds bound", n)
	}
}

func TestRateLimitConcurrent(t *testing.T) {
	clk := newFakeClock()
	rl, _ := NewRateLimiter(RateLimitConfig{Max: 100, Window: time.Minute, Now: clk.Now})
	h := rl.Middleware(okHandler())
	var ok, limited atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				// all goroutines share one client plus their own one
				for _, ip := range []string{"192.0.2.1:1", fmt.Sprintf("192.0.2.%d:1", 100+g)} {
					rec := doReq(h, ip, "/")
					if ip == "192.0.2.1:1" {
						if rec.Code == 200 {
							ok.Add(1)
						} else {
							limited.Add(1)
						}
					}
				}
			}
		}(g)
	}
	wg.Wait()
	if ok.Load() != 100 || limited.Load() != 700 {
		t.Fatalf("shared client: ok=%d limited=%d, want 100/700", ok.Load(), limited.Load())
	}
}
