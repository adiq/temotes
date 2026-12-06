package httpx

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// ContentTypeJSON is the media type of every JSON response (as in v1).
const ContentTypeJSON = "application/json"

// WriteError writes {"error":"<msg>"} with the given status, matching the
// v1 error shape byte for byte (encoding/json escaping, no trailing newline).
// Any Content-Encoding / ETag / Content-Length already set on w is dropped.
func WriteError(w http.ResponseWriter, status int, msg string) {
	b, err := json.Marshal(struct {
		Error string `json:"error"`
	}{msg})
	if err != nil { // cannot happen for a string; keep the shape anyway
		b = []byte(`{"error":"Internal Server Error"}`)
	}
	writeRaw(w, status, b)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	h := w.Header()
	h.Del("Content-Encoding")
	h.Del("Etag")
	h.Set("Content-Type", ContentTypeJSON)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// WriteJSONBytes writes a pre-encoded JSON body. etag (quoted or not; a W/
// prefix marks it weak) and cacheControl are set when non-empty. For GET and
// HEAD with status 200, an If-None-Match that matches etag (weak comparison,
// lists and "*" supported) yields 304 Not Modified with no body. HEAD gets
// the headers (including Content-Length) without the body. The Compress
// middleware may still compress the body on the fly.
func WriteJSONBytes(w http.ResponseWriter, r *http.Request, status int, body []byte, etag, cacheControl string) {
	WritePrecompressed(w, r, status, ContentTypeJSON, Variants{Identity: body}, etag, cacheControl)
}

// WritePrecompressed serves the best of v's variants for the request's
// Accept-Encoding without recompressing, with the same ETag / 304 / HEAD
// semantics as WriteJSONBytes. When an encoded variant is chosen it sets
// Content-Encoding (so the Compress middleware passes it through), weakens a
// strong ETag, and always adds Vary: Accept-Encoding when v holds more than
// one variant. When only Identity is chosen the Compress middleware may
// still compress it (e.g. client accepts zstd but v only has gzip).
// contentType defaults to application/json when empty.
func WritePrecompressed(w http.ResponseWriter, r *http.Request, status int, contentType string, v Variants, etag, cacheControl string) {
	h := w.Header()

	var offered [2]string
	n := 0
	if v.Zstd != nil {
		offered[n] = EncodingZstd
		n++
	}
	if v.Gzip != nil {
		offered[n] = EncodingGzip
		n++
	}
	enc := ""
	if n > 0 {
		addVary(h, "Accept-Encoding")
		enc = negotiate(r.Header.Get("Accept-Encoding"), offered[:n])
	}

	etag = formatETag(etag)
	if enc != "" && etag != "" && !strings.HasPrefix(etag, "W/") {
		etag = "W/" + etag
	}
	if etag != "" {
		h.Set("Etag", etag)
	}
	if cacheControl != "" {
		h.Set("Cache-Control", cacheControl)
	}

	if status == http.StatusOK && etag != "" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		if inm := r.Header.Get("If-None-Match"); inm != "" && ETagMatch(inm, etag) {
			h.Del("Content-Length")
			h.Del("Content-Type")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	body := v.Get(enc)
	if contentType == "" {
		contentType = ContentTypeJSON
	}
	h.Set("Content-Type", contentType)
	if enc != "" {
		h.Set("Content-Encoding", enc)
	} else {
		h.Del("Content-Encoding")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// formatETag quotes a bare tag; values already quoted or W/-prefixed are
// returned unchanged.
func formatETag(s string) string {
	if s == "" || strings.HasPrefix(s, `"`) || strings.HasPrefix(s, `W/"`) {
		return s
	}
	return `"` + s + `"`
}

// ETagMatch reports whether an If-None-Match header value matches etag
// using the weak comparison of RFC 9110 §8.8.3.2 ("*" matches anything).
func ETagMatch(ifNoneMatch, etag string) bool {
	want := opaqueTag(formatETag(etag))
	if want == "" {
		return false
	}
	s := strings.TrimSpace(ifNoneMatch)
	if s == "*" {
		return true
	}
	for {
		s = strings.TrimLeft(s, " \t,")
		if s == "" {
			return false
		}
		s = strings.TrimPrefix(s, "W/")
		if len(s) == 0 || s[0] != '"' {
			return false // malformed
		}
		end := strings.IndexByte(s[1:], '"')
		if end < 0 {
			return false
		}
		if s[:end+2] == want {
			return true
		}
		s = s[end+2:]
	}
}

// opaqueTag strips the weakness indicator: W/"x" -> "x".
func opaqueTag(etag string) string {
	t := strings.TrimPrefix(etag, "W/")
	if len(t) < 2 || t[0] != '"' || t[len(t)-1] != '"' {
		return ""
	}
	return t
}
