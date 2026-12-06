package httpx

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestWriteError(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Etag", `"stale"`)
	rec.Header().Set("Content-Encoding", "gzip")
	WriteError(rec, http.StatusBadRequest, `Invalid service: "x" <&>`)
	if rec.Code != 400 {
		t.Fatal(rec.Code)
	}
	if got, want := rec.Body.String(), `{"error":"Invalid service: \"x\" \u003c\u0026\u003e"}`; got != want {
		t.Errorf("body %s want %s", got, want)
	}
	if rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Etag") != "" ||
		rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Content-Length") != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("headers %v", rec.Header())
	}
}

func TestETagMatch(t *testing.T) {
	tests := []struct {
		inm, etag string
		want      bool
	}{
		{`"abc"`, `"abc"`, true},
		{`W/"abc"`, `"abc"`, true},
		{`"abc"`, `W/"abc"`, true},
		{`"abc"`, `abc`, true},
		{`"x", "abc"`, `"abc"`, true},
		{`"x",W/"abc"`, `"abc"`, true},
		{`"a,b", "abc"`, `"abc"`, true},
		{`"a,b"`, `"a"`, false},
		{`*`, `"abc"`, true},
		{` * `, `"abc"`, true},
		{`"abcd"`, `"abc"`, false},
		{`abc`, `"abc"`, false},
		{`"abc`, `"abc"`, false},
		{``, `"abc"`, false},
		{`"abc"`, ``, false},
	}
	for _, tt := range tests {
		if got := ETagMatch(tt.inm, tt.etag); got != tt.want {
			t.Errorf("ETagMatch(%q, %q) = %v", tt.inm, tt.etag, got)
		}
	}
}

func TestWriteJSONBytesConditional(t *testing.T) {
	body := []byte(`{"a":1}`)
	serve := func(method, inm string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/", nil)
		if inm != "" {
			r.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		WriteJSONBytes(rec, r, http.StatusOK, body, "v1", "public, max-age=60")
		return rec
	}

	rec := serve("GET", "")
	if rec.Code != 200 || rec.Body.String() != `{"a":1}` {
		t.Fatalf("get: %d %q", rec.Code, rec.Body)
	}
	if h := rec.Header(); h.Get("Etag") != `"v1"` || h.Get("Cache-Control") != "public, max-age=60" ||
		h.Get("Content-Type") != "application/json" || h.Get("Content-Length") != "7" {
		t.Errorf("headers %v", h)
	}

	for _, inm := range []string{`"v1"`, `W/"v1"`, `"other", "v1"`, `*`} {
		rec = serve("GET", inm)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Errorf("INM %s: %d %q", inm, rec.Code, rec.Body)
		}
		if rec.Header().Get("Etag") != `"v1"` || rec.Header().Get("Cache-Control") == "" || rec.Header().Get("Content-Type") != "" {
			t.Errorf("304 headers %v", rec.Header())
		}
	}
	if rec = serve("GET", `"v2"`); rec.Code != 200 {
		t.Errorf("non-matching INM: %d", rec.Code)
	}

	rec = serve("HEAD", "")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "7" {
		t.Errorf("head: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	if rec = serve("HEAD", `"v1"`); rec.Code != 304 {
		t.Errorf("head INM: %d", rec.Code)
	}

	// Non-200 statuses never produce 304.
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("If-None-Match", `"v1"`)
	rec = httptest.NewRecorder()
	WriteJSONBytes(rec, r, http.StatusNotFound, body, "v1", "")
	if rec.Code != 404 {
		t.Errorf("404 with INM: %d", rec.Code)
	}
}
