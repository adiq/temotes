package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/adiq/temotes/internal/httpapi/apitest"
	"github.com/adiq/temotes/internal/store/redis"
)

func TestHealth(t *testing.T) {
	mr := miniredis.RunT(t)
	st, err := redis.New(redis.Config{Addr: mr.Addr()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := apitest.New(t, apitest.Options{Store: st})

	for _, p := range []string{"/livez", "/readyz"} {
		w := e.Get(t, p)
		if w.Code != 200 || w.Body.String() != "OK" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %q %v", p, w.Code, w.Body, w.Header())
		}
	}
	mr.Close()
	if w := e.Get(t, "/readyz"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with the store down: %d", w.Code)
	}
	if w := e.Get(t, "/livez"); w.Code != 200 {
		t.Fatalf("livez with the store down: %d", w.Code)
	}
}

func TestFallback(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	for _, tc := range []struct {
		method, path string
		code         int
		ctype, body  string
	}{
		{"GET", "/nope", 404, "application/json", `{"error":"Not Found"}`},
		{"POST", "/livez", 405, "application/json", `{"error":"Method Not Allowed"}`},
		{"POST", "/v1/global/emotes/7tv", 404, "application/json", `{"error":"Not Found"}`},
		{"GET", "/V1/Global/Emotes/BTTV/", 200, "application/json", ""},
		{"GET", "/v2/nope", 404, "application/problem+json", `{"title":"Not Found","status":404,"detail":"no such route"}`},
	} {
		w := e.Do(t, tc.method, tc.path, nil)
		if w.Code != tc.code || w.Header().Get("Content-Type") != tc.ctype || (tc.body != "" && w.Body.String() != tc.body) {
			t.Errorf("%s %s: %d %q %s", tc.method, tc.path, w.Code, w.Header().Get("Content-Type"), w.Body)
		}
	}
}

// benchWriter is a minimal reusable ResponseWriter, so the benchmark
// measures the handler rather than httptest.ResponseRecorder.
type benchWriter struct {
	h    http.Header
	code int
	n    int
}

func (w *benchWriter) Header() http.Header         { return w.h }
func (w *benchWriter) WriteHeader(code int)        { w.code = code }
func (w *benchWriter) Write(b []byte) (int, error) { w.n += len(b); return len(b), nil }

// BenchmarkHotPath serves a repeated request through the full handler
// (middleware chain, channel resolution from memory, fresh-set fast path,
// assembled-response cache, precompressed write).
func BenchmarkHotPath(b *testing.B) {
	e := apitest.New(b, apitest.Options{})
	for _, bc := range []struct{ name, path, enc string }{
		{"v1/channel/all/gzip", "/v1/channel/adiq/emotes/all", "gzip, deflate, br"},
		{"v1/channel/all/identity", "/v1/channel/adiq/emotes/all", ""},
		{"v1/global/all/gzip", "/v1/global/emotes/all", "gzip, deflate, br"},
		{"v1/channel/numeric/7tv.bttv.ffz", "/v1/channel/717013/emotes/7tv.bttv.ffz", "gzip"},
		{"v2/channel/all/gzip", "/v2/channels/adiq/emotes/all", "gzip, deflate, br"},
		{"v2/channel/all/filtered", "/v2/channels/adiq/emotes/all?formats=webp&scales=1", "gzip"},
	} {
		b.Run(bc.name, func(b *testing.B) {
			r := httptest.NewRequest(http.MethodGet, bc.path, nil)
			if bc.enc != "" {
				r.Header.Set("Accept-Encoding", bc.enc)
			}
			r.RemoteAddr = "192.0.2.1:1234"
			w := &benchWriter{h: http.Header{}}
			e.Handler.ServeHTTP(w, r) // warm every cache
			if w.code != 200 || w.n == 0 {
				b.Fatalf("%s: %d", bc.path, w.code)
			}
			b.ReportAllocs()
			for b.Loop() {
				clear(w.h)
				w.code, w.n = 0, 0
				e.Handler.ServeHTTP(w, r)
			}
			if w.code != 200 {
				b.Fatalf("%s: %d", bc.path, w.code)
			}
		})
	}
}
