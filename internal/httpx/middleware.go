package httpx

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

// Recover turns a handler panic into a 500 {"error":"Internal Server
// Error"} response and logs it with the stack; the process never crashes.
// If the response had already started, the connection is aborted instead
// (by re-raising http.ErrAbortHandler, which net/http handles silently), so
// the client sees a truncated response rather than a corrupt "success".
// A panic with http.ErrAbortHandler itself is propagated unchanged.
func Recover(log *slog.Logger) func(http.Handler) http.Handler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sw := wrapStatus(w)
			defer func() {
				p := recover()
				if p == nil {
					return
				}
				if p == http.ErrAbortHandler { //nolint:errorlint // recover() value, compared by identity as net/http documents
					panic(p)
				}
				log.LogAttrs(r.Context(), slog.LevelError, "panic serving request",
					slog.String("method", r.Method),
					slog.String("route", routeOf(r)),
					slog.String("path", r.URL.Path),
					slog.String("panic", fmt.Sprint(p)),
					slog.String("stack", string(debug.Stack())),
				)
				if sw.wroteHeader {
					panic(http.ErrAbortHandler)
				}
				h := sw.Header()
				for _, k := range []string{"Cache-Control", "Vary", "Content-Range", "Last-Modified"} {
					h.Del(k)
				}
				WriteError(sw, http.StatusInternalServerError, "Internal Server Error")
			}()
			next.ServeHTTP(sw, r)
		})
	}
}

func routeOf(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return "unmatched"
}

// AccessLog logs one line per request at Info (Error for 5xx) with method,
// route pattern, path, status, bytes (as sent, i.e. after compression),
// duration and client IP. Place it inside ClientIP and outside anything
// that could replace the request (see package doc).
func AccessLog(log *slog.Logger) func(http.Handler) http.Handler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := wrapStatus(w)
			done := false
			defer func() {
				status := sw.Status()
				if !done && !sw.wroteHeader {
					status = http.StatusInternalServerError // panicking
				}
				level := slog.LevelInfo
				if status >= 500 {
					level = slog.LevelError
				}
				ctx := r.Context()
				if !log.Enabled(ctx, level) {
					return
				}
				ip := ""
				if a := ClientAddr(r); a.IsValid() {
					ip = a.String()
				}
				log.LogAttrs(ctx, level, "request",
					slog.String("method", r.Method),
					slog.String("route", routeOf(r)),
					slog.String("path", r.URL.Path),
					slog.Int("status", status),
					slog.Int64("bytes", sw.bytes),
					slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
					slog.String("client_ip", ip),
				)
			}()
			next.ServeHTTP(sw, r)
			done = true
		})
	}
}

// HTTPMetrics is the narrow interface Metrics needs; *obs.Metrics
// implements it.
type HTTPMetrics interface {
	RequestStarted()
	// RequestFinished: route is the ServeMux pattern ("" when unmatched),
	// bytes are body bytes as sent.
	RequestFinished(route, method string, status int, bytes int64, dur time.Duration)
}

// Metrics records per-request metrics keyed by route PATTERN (r.Pattern),
// never by raw path. Place it outside anything that could replace the
// request (see package doc). A nil m disables it.
func Metrics(m HTTPMetrics) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if m == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := wrapStatus(w)
			done := false
			m.RequestStarted()
			defer func() {
				status := sw.Status()
				if !done && !sw.wroteHeader {
					status = http.StatusInternalServerError
				}
				m.RequestFinished(r.Pattern, r.Method, status, sw.bytes, time.Since(start))
			}()
			next.ServeHTTP(sw, r)
			done = true
		})
	}
}

// CORS makes the fully public API callable from any origin:
// Access-Control-Allow-Origin: * and exposed ETag / X-RateLimit-* /
// Deprecation / Link on every
// response. A preflight (OPTIONS with Origin and
// Access-Control-Request-Method) is answered 204 here, without reaching the
// rest of the chain: methods GET, HEAD, OPTIONS; the requested headers are
// reflected when syntactically valid (no credentials are ever allowed, so
// reflection is safe); Access-Control-Max-Age: 86400.
func CORS() func(http.Handler) http.Handler {
	const (
		exposed = "ETag, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset, Retry-After, Deprecation, Link"
		methods = "GET, HEAD, OPTIONS"
	)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", "*")
			if r.Method == http.MethodOptions && r.Header.Get("Origin") != "" &&
				r.Header.Get("Access-Control-Request-Method") != "" {
				h.Set("Access-Control-Allow-Methods", methods)
				if req := r.Header.Get("Access-Control-Request-Headers"); req != "" && validHeaderList(req) {
					h.Set("Access-Control-Allow-Headers", req)
				}
				h.Set("Access-Control-Max-Age", "86400")
				addVary(h, "Access-Control-Request-Headers")
				h.Set("Content-Length", "0")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			h.Set("Access-Control-Expose-Headers", exposed)
			next.ServeHTTP(w, r)
		})
	}
}

func validHeaderList(s string) bool {
	if len(s) > 1024 {
		return false
	}
	for _, name := range strings.Split(s, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		for i := 0; i < len(name); i++ {
			if !isTokenChar(name[i]) {
				return false
			}
		}
	}
	return true
}

func isTokenChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}
