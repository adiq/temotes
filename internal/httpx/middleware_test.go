package httpx

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChainOrder(t *testing.T) {
	var order []string
	mk := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	Chain(mk("a"), nil, mk("b"), mk("c"))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		order = append(order, "h")
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if got := strings.Join(order, ""); got != "abch" {
		t.Fatalf("order %s", got)
	}
}

func TestRecover(t *testing.T) {
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))
	h := Recover(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Etag", `"x"`)
		w.Header().Set("Cache-Control", "public, max-age=60")
		panic("boom")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 500 || rec.Body.String() != `{"error":"Internal Server Error"}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
	if rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Etag") != "" || rec.Header().Get("Cache-Control") != "" {
		t.Errorf("headers %v", rec.Header())
	}
	if !strings.Contains(logBuf.String(), `"panic":"boom"`) || !strings.Contains(logBuf.String(), "goroutine") {
		t.Errorf("log %s", logBuf.String())
	}
}

func TestRecoverAfterHeadersAborts(t *testing.T) {
	h := Recover(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("partial"))
		panic("late")
	}))
	defer func() {
		if p := recover(); p != http.ErrAbortHandler { //nolint:errorlint // recover() value
			t.Fatalf("want ErrAbortHandler, got %v", p)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}

// A real server must survive a panicking handler and keep serving.
func TestRecoverRealServer(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) { panic("x") })
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	srv := httptest.NewServer(Recover(nil)(mux))
	defer srv.Close()
	for _, p := range []string{"/panic", "/ok"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if want := map[string]int{"/panic": 500, "/ok": 200}[p]; resp.StatusCode != want {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
}

func TestCORS(t *testing.T) {
	reached := false
	h := CORS()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(200)
	}))

	r := httptest.NewRequest("OPTIONS", "/v1/global/emotes/all", nil)
	r.Header.Set("Origin", "https://example.com")
	r.Header.Set("Access-Control-Request-Method", "GET")
	r.Header.Set("Access-Control-Request-Headers", "If-None-Match, X-Custom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if reached || rec.Code != 204 {
		t.Fatalf("preflight: reached=%v code=%d", reached, rec.Code)
	}
	want := map[string]string{
		"Access-Control-Allow-Origin":  "*",
		"Access-Control-Allow-Methods": "GET, HEAD, OPTIONS",
		"Access-Control-Allow-Headers": "If-None-Match, X-Custom",
		"Access-Control-Max-Age":       "86400",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q want %q", k, got, v)
		}
	}
	if rec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Error("credentials must never be allowed")
	}

	// Invalid requested headers are not reflected.
	r.Header.Set("Access-Control-Request-Headers", "X-Ok, bad header\r\n")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Header().Get("Access-Control-Allow-Headers") != "" {
		t.Errorf("reflected invalid headers")
	}

	// Simple request.
	r = httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Origin", "https://example.com")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if !reached || rec.Header().Get("Access-Control-Allow-Origin") != "*" ||
		rec.Header().Get("Access-Control-Expose-Headers") != "ETag, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset, Retry-After, Deprecation, Link" {
		t.Errorf("simple: %v", rec.Header())
	}
}

type fakeHTTPMetrics struct {
	mu       sync.Mutex
	inflight int
	calls    []string
}

func (f *fakeHTTPMetrics) RequestStarted() { f.mu.Lock(); f.inflight++; f.mu.Unlock() }
func (f *fakeHTTPMetrics) RequestFinished(route, method string, status int, bytes int64, d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inflight--
	f.calls = append(f.calls, strings.Join([]string{route, method, http.StatusText(status), string(rune('0' + bytes%10))}, "|"))
}

// The full recommended chain: route pattern and client IP must reach the
// access log and metrics even though ClientIP clones the request.
func TestFullChainObservability(t *testing.T) {
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))
	fm := &fakeHTTPMetrics{}
	comp := newCompressor(t)
	rl, _ := NewRateLimiter(RateLimitConfig{Max: 100, Window: time.Minute})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/channel/{channel}/id", func(w http.ResponseWriter, r *http.Request) {
		WriteJSONBytes(w, r, 200, []byte(`{"id":1}`), "", "")
	})
	mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("x") })

	h := Chain(
		Recover(log),
		ClientIP(ClientIPConfig{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "CF-Connecting-IP"}),
		AccessLog(log),
		Metrics(fm),
		CORS(),
		rl.Middleware,
		comp.Middleware,
	)(mux)

	do := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = "10.0.0.1:1234"
		r.Header.Set("CF-Connecting-IP", "198.51.100.4")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if rec := do("/v1/channel/somechannel/id"); rec.Code != 200 || rec.Header().Get("X-RateLimit-Remaining") != "99" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	if rec := do("/nope"); rec.Code != 404 {
		t.Fatalf("404 expected, got %d", rec.Code)
	}
	if rec := do("/boom"); rec.Code != 500 {
		t.Fatalf("500 expected, got %d", rec.Code)
	}

	fm.mu.Lock()
	calls := strings.Join(fm.calls, "\n")
	inflight := fm.inflight
	fm.mu.Unlock()
	if inflight != 0 {
		t.Errorf("inflight %d", inflight)
	}
	for _, want := range []string{
		"GET /v1/channel/{channel}/id|GET|OK|8",
		"|GET|Not Found|",
		"GET /boom|GET|Internal Server Error|",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("metrics calls missing %q:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "somechannel") {
		t.Error("raw path leaked into metrics")
	}

	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		if m["msg"] == "request" {
			lines = append(lines, m)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("access log lines: %d\n%s", len(lines), logBuf.String())
	}
	first := lines[0]
	if first["route"] != "GET /v1/channel/{channel}/id" || first["client_ip"] != "198.51.100.4" ||
		first["status"] != float64(200) || first["bytes"] != float64(8) || first["path"] != "/v1/channel/somechannel/id" {
		t.Errorf("access log %v", first)
	}
	if lines[2]["status"] != float64(500) || lines[2]["level"] != "ERROR" {
		t.Errorf("panic access log %v", lines[2])
	}
}

func TestMetricsNilDisabled(t *testing.T) {
	called := false
	h := Metrics(nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if !called {
		t.Fatal("handler not called")
	}
}
