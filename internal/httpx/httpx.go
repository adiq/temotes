// Package httpx holds transport-level HTTP middleware and response helpers
// for net/http (Go 1.22+ ServeMux patterns).
//
// Recommended order (outermost first):
//
//	httpx.Chain(
//		httpx.Recover(log),
//		httpx.ClientIP(ipCfg),     // clones the request (context); must be OUTSIDE AccessLog/Metrics
//		httpx.AccessLog(log),
//		httpx.Metrics(metrics),
//		httpx.CORS(),
//		limiter.Middleware,        // from NewRateLimiter
//		httpx.Compress(httpx.CompressOptions{}),
//	)(mux)
//
// AccessLog and Metrics read the route from r.Pattern AFTER the handler
// returns, which works because http.ServeMux sets Pattern on the *Request it
// is given. Nothing between them and the mux may replace the request
// (r.WithContext, http.StripPrefix, http.MaxBytesHandler, ...), or the route
// label degrades to "unmatched". None of the middleware in this package
// except ClientIP replaces the request.
package httpx

import (
	"bufio"
	"net"
	"net/http"
)

// Middleware is the standard net/http middleware shape.
type Middleware = func(http.Handler) http.Handler

// Chain composes middleware so that mw[0] is the outermost.
func Chain(mw ...func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		for i := len(mw) - 1; i >= 0; i-- {
			if mw[i] != nil {
				h = mw[i](h)
			}
		}
		return h
	}
}

// statusWriter records the status code and body bytes written. Middleware
// reuses an existing *statusWriter instead of stacking a second one.
type statusWriter struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

// wrapStatus returns w itself when it already is a *statusWriter.
func wrapStatus(w http.ResponseWriter) *statusWriter {
	if sw, ok := w.(*statusWriter); ok {
		return sw
	}
	return &statusWriter{ResponseWriter: w}
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		// 1xx informational responses (except 101) precede the real one.
		if code < 200 && code != http.StatusSwitchingProtocols {
			w.ResponseWriter.WriteHeader(code)
			return
		}
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// Status returns the status sent, or 200 if the handler wrote nothing
// (net/http then sends 200).
func (w *statusWriter) Status() int {
	if !w.wroteHeader {
		return http.StatusOK
	}
	return w.status
}

func (w *statusWriter) Flush() {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
