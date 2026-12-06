package httpx

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
)

func TestNegotiate(t *testing.T) {
	offered := []string{"zstd", "gzip"}
	tests := []struct{ header, want string }{
		{"", ""},
		{"gzip", "gzip"},
		{"GZIP", "gzip"},
		{"x-gzip", "gzip"},
		{"gzip, deflate, br, zstd", "zstd"},
		{"gzip;q=1.0, zstd;q=0.5", "gzip"},
		{"gzip;q=0, zstd;q=0", ""},
		{"br", ""},
		{"*", "zstd"},
		{"*;q=0.1, gzip;q=0.5", "gzip"},
		{"*, zstd;q=0", "gzip"},
		{"identity", ""},
		{"gzip;q=bogus", ""},
		{"gzip ; q=0.8 , zstd ; q=0.9", "zstd"},
	}
	for _, tt := range tests {
		if got := negotiate(tt.header, offered); got != tt.want {
			t.Errorf("negotiate(%q) = %q, want %q", tt.header, got, tt.want)
		}
	}
	if got := negotiate("gzip, zstd", []string{"gzip", "zstd"}); got != "gzip" {
		t.Errorf("tie should follow server preference, got %q", got)
	}
}

func newCompressor(t *testing.T) *Compressor {
	t.Helper()
	c, err := NewCompressor(CompressOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func decode(t *testing.T, enc string, b []byte) string {
	t.Helper()
	switch enc {
	case "gzip":
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	case "zstd":
		r, err := zstd.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	return string(b)
}

var bigJSON = []byte(`[` + strings.Repeat(`{"code":"Kappa","id":"25"},`, 200) + `{}]`)

func serveThrough(h http.Handler, method, ae string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/", nil)
	if ae != "" {
		r.Header.Set("Accept-Encoding", ae)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestCompressOnTheFly(t *testing.T) {
	c := newCompressor(t)
	jsonH := c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSONBytes(w, r, 200, bigJSON, "abc", "public, max-age=1")
	}))
	for _, enc := range []string{"gzip", "zstd"} {
		rec := serveThrough(jsonH, "GET", enc)
		h := rec.Header()
		if h.Get("Content-Encoding") != enc || h.Get("Content-Length") != "" || h.Get("Vary") != "Accept-Encoding" {
			t.Fatalf("%s headers %v", enc, h)
		}
		if h.Get("Etag") != `W/"abc"` {
			t.Errorf("%s: strong ETag not weakened: %q", enc, h.Get("Etag"))
		}
		if rec.Body.Len() >= len(bigJSON) {
			t.Errorf("%s: not smaller", enc)
		}
		if got := decode(t, enc, rec.Body.Bytes()); got != string(bigJSON) {
			t.Errorf("%s: roundtrip mismatch", enc)
		}
	}

	// No Accept-Encoding: identity, but Vary still set.
	rec := serveThrough(jsonH, "GET", "")
	if rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Vary") != "Accept-Encoding" ||
		!bytes.Equal(rec.Body.Bytes(), bigJSON) || rec.Header().Get("Etag") != `"abc"` {
		t.Errorf("identity: %v", rec.Header())
	}

	// HEAD: headers as for GET, no body.
	rec = serveThrough(jsonH, "HEAD", "gzip")
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Body.Len() != 0 {
		t.Errorf("head: %v %d", rec.Header(), rec.Body.Len())
	}

	// 304 passes through untouched.
	rec = serveThrough(jsonH, "GET", "gzip", "If-None-Match", `"abc"`)
	if rec.Code != 304 || rec.Header().Get("Content-Encoding") != "" || rec.Body.Len() != 0 {
		t.Errorf("304: %d %v", rec.Code, rec.Header())
	}
}

func TestCompressSkips(t *testing.T) {
	c := newCompressor(t)
	tests := []struct {
		name     string
		handler  http.HandlerFunc
		wantVary bool
	}{
		{"small body", func(w http.ResponseWriter, r *http.Request) {
			WriteJSONBytes(w, r, 200, []byte(`{"a":1}`), "", "")
		}, true},
		{"small streamed body", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			for i := 0; i < 10; i++ {
				_, _ = w.Write([]byte(`{"a":1}`))
			}
		}, true},
		{"binary type", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(bigJSON)
		}, false},
		{"already encoded", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write(bigJSON)
		}, false},
		{"no-transform", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-transform")
			_, _ = w.Write(bigJSON)
		}, false},
		{"no content", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serveThrough(c.Middleware(tt.handler), "GET", "gzip, zstd")
			if ce := rec.Header().Get("Content-Encoding"); ce == "gzip" || ce == "zstd" {
				t.Errorf("compressed: %v", rec.Header())
			}
			if got := rec.Header().Get("Vary") == "Accept-Encoding"; got != tt.wantVary {
				t.Errorf("vary = %v, want %v", rec.Header().Values("Vary"), tt.wantVary)
			}
		})
	}
	rec := serveThrough(c.Middleware(tests[1].handler), "GET", "gzip")
	if rec.Header().Get("Content-Length") != "70" || rec.Body.Len() != 70 {
		t.Errorf("small streamed body: %v len=%d", rec.Header(), rec.Body.Len())
	}
}

func TestCompressStreamingAndFlush(t *testing.T) {
	c := newCompressor(t)
	h := c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hello "))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
		for i := 0; i < 300; i++ {
			fmt.Fprintf(w, "line %d\n", i)
		}
	}))
	for _, enc := range []string{"gzip", "zstd"} {
		rec := serveThrough(h, "GET", enc)
		if rec.Header().Get("Content-Encoding") != enc || !rec.Flushed {
			t.Fatalf("%s: %v flushed=%v", enc, rec.Header(), rec.Flushed)
		}
		got := decode(t, enc, rec.Body.Bytes())
		if !strings.HasPrefix(got, "hello line 0\n") || !strings.HasSuffix(got, "line 299\n") {
			t.Errorf("%s: body %q...", enc, got[:20])
		}
	}
}

func TestPrecompressed(t *testing.T) {
	c := newCompressor(t)
	v := c.Precompress(bigJSON)
	if v.Gzip == nil || v.Zstd == nil || !bytes.Equal(v.Identity, bigJSON) {
		t.Fatalf("variants: gzip=%d zstd=%d", len(v.Gzip), len(v.Zstd))
	}
	if decode(t, "gzip", v.Gzip) != string(bigJSON) || decode(t, "zstd", v.Zstd) != string(bigJSON) {
		t.Fatal("variant roundtrip")
	}
	if small := c.Precompress([]byte(`{}`)); small.Gzip != nil || small.Zstd != nil {
		t.Error("small body precompressed")
	}

	serveV := func(v Variants) http.Handler {
		return c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			WritePrecompressed(w, r, 200, "", v, `"e1"`, "public, max-age=5")
		}))
	}
	h := serveV(v)
	for _, tc := range []struct {
		ae, wantEnc string
		want        []byte
	}{
		{"gzip", "gzip", v.Gzip},
		{"gzip, zstd", "zstd", v.Zstd},
		{"br", "", bigJSON},
		{"", "", bigJSON},
	} {
		rec := serveThrough(h, "GET", tc.ae)
		if rec.Header().Get("Content-Encoding") != tc.wantEnc || !bytes.Equal(rec.Body.Bytes(), tc.want) {
			t.Errorf("AE %q: enc=%q len=%d (want exact precompressed bytes)", tc.ae, rec.Header().Get("Content-Encoding"), rec.Body.Len())
		}
		if vary := rec.Header().Values("Vary"); len(vary) != 1 || vary[0] != "Accept-Encoding" {
			t.Errorf("AE %q: vary %v", tc.ae, vary)
		}
		if tc.wantEnc != "" {
			if rec.Header().Get("Etag") != `W/"e1"` || rec.Header().Get("Content-Length") != fmt.Sprint(len(tc.want)) {
				t.Errorf("AE %q: headers %v", tc.ae, rec.Header())
			}
		}
	}

	// HEAD and 304 on the precompressed path.
	rec := serveThrough(h, "HEAD", "gzip")
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Content-Length") != fmt.Sprint(len(v.Gzip)) || rec.Body.Len() != 0 {
		t.Errorf("head: %v", rec.Header())
	}
	rec = serveThrough(h, "GET", "gzip", "If-None-Match", `W/"e1"`)
	if rec.Code != 304 || rec.Body.Len() != 0 {
		t.Errorf("304: %d", rec.Code)
	}

	// Variant missing for the client's coding: middleware compresses identity.
	rec = serveThrough(serveV(Variants{Identity: bigJSON, Gzip: v.Gzip}), "GET", "zstd")
	if rec.Header().Get("Content-Encoding") != "zstd" || decode(t, "zstd", rec.Body.Bytes()) != string(bigJSON) {
		t.Errorf("fallback on-the-fly: %v", rec.Header())
	}
}

func TestCompressConcurrentPooling(t *testing.T) {
	c := newCompressor(t)
	h := c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := bytes.Repeat([]byte(r.URL.Query().Get("x")), 2000)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(body)
	}))
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				enc := []string{"gzip", "zstd"}[(g+i)%2]
				x := fmt.Sprintf("%c", 'a'+g)
				r := httptest.NewRequest("GET", "/?x="+x, nil)
				r.Header.Set("Accept-Encoding", enc)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				if got := decode(t, enc, rec.Body.Bytes()); got != strings.Repeat(x, 2000) {
					t.Errorf("g%d i%d: corrupted body", g, i)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestNewCompressorValidation(t *testing.T) {
	if _, err := NewCompressor(CompressOptions{Encodings: []string{"br"}}); err == nil {
		t.Error("br accepted")
	}
	if _, err := NewCompressor(CompressOptions{GzipLevel: 42}); err == nil {
		t.Error("bad level accepted")
	}
}
