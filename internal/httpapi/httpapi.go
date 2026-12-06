// Package httpapi assembles the public HTTP handler: a stdlib ServeMux with
// the health endpoints, the frozen v1 API, the huma-based v2 API and JSON
// 404/405 answers for everything else, wrapped in the httpx middleware chain
// (recover, client IP, access log, metrics, CORS, rate limit, compression).
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/adiq/temotes/internal/config"
	"github.com/adiq/temotes/internal/httpapi/apiutil"
	v1 "github.com/adiq/temotes/internal/httpapi/v1"
	v2 "github.com/adiq/temotes/internal/httpapi/v2"
	"github.com/adiq/temotes/internal/httpx"
	"github.com/adiq/temotes/internal/service"
)

// Encoders are the fragment encoders of every API version, to register with
// service.New.
func Encoders() []service.Encoder { return []service.Encoder{v1.Encoder(), v2.Encoder()} }

// Pinger reports whether a dependency is reachable (store.Store implements
// it).
type Pinger interface {
	Ping(ctx context.Context) error
}

// Options configures New.
type Options struct {
	Config     config.Config
	Service    *service.Service
	Responses  *service.ResponseCache
	Compressor *httpx.Compressor
	// Store is pinged by /readyz; nil means always ready.
	Store Pinger
	// Metrics may be nil (no request metrics).
	Metrics httpx.HTTPMetrics
	Logger  *slog.Logger
	// Version is the build version (OpenAPI info.version).
	Version string
	// Now is the rate limiter's clock (tests); default time.Now.
	Now func() time.Time
	// Mount, if set, may register extra routes (e.g. a landing page) on the
	// mux before the catch-all handlers are added.
	Mount func(mux *http.ServeMux)
}

// ReadyTimeout bounds the readiness check's store ping.
const ReadyTimeout = time.Second

// New builds the public handler.
func New(o Options) (http.Handler, error) {
	if o.Service == nil || o.Responses == nil || o.Compressor == nil {
		return nil, errors.New("httpapi: Service, Responses and Compressor are required")
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	hdr := apiutil.NewCacheHeaders(o.Config)
	mux := http.NewServeMux()

	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { writeText(w, http.StatusOK, "OK") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if o.Store != nil {
			ctx, cancel := context.WithTimeout(r.Context(), ReadyTimeout)
			err := o.Store.Ping(ctx)
			cancel()
			if err != nil {
				log.WarnContext(r.Context(), "readiness: store ping failed", "err", err)
				writeText(w, http.StatusServiceUnavailable, "Service Unavailable")
				return
			}
		}
		writeText(w, http.StatusOK, "OK")
	})

	h1, err := v1.New(o.Service, o.Responses, hdr, log)
	if err != nil {
		return nil, err
	}
	h1.Register(mux)
	if _, err := v2.Register(mux, v2.Deps{
		Service:   o.Service,
		Responses: o.Responses,
		Headers:   hdr,
		Logger:    log,
		Version:   o.Version,
		ServerURL: o.Config.PublicBaseURL,
	}); err != nil {
		return nil, err
	}
	if o.Mount != nil {
		o.Mount(mux)
	}
	fb := &fallback{mux: mux}
	mux.Handle("/", fb)
	mux.Handle("/v2/", fb)

	var limit func(http.Handler) http.Handler
	if o.Config.RateLimit.Enabled {
		rl, err := httpx.NewRateLimiter(httpx.RateLimitConfig{
			Max:    o.Config.RateLimit.Max,
			Window: o.Config.RateLimit.Window,
			Skip:   skipRateLimit,
			Now:    o.Now,
		})
		if err != nil {
			return nil, err
		}
		limit = rl.Middleware
	}
	return httpx.Chain(
		httpx.Recover(log),
		httpx.ClientIP(httpx.ClientIPConfig{TrustedProxies: o.Config.TrustedProxiesCopy(), Header: o.Config.ClientIPHeader}),
		httpx.AccessLog(log),
		httpx.Metrics(o.Metrics),
		httpx.CORS(),
		deprecateV1,
		limit,
		o.Compressor.Middleware,
	)(mux), nil
}

// V1 deprecation signalling (RFC 9745): every /v1 response carries
// Deprecation (the date v1 was deprecated) and a Link to the migration
// guide. There is no Sunset: no shutdown date has been decided.
const (
	// V1DeprecationDate is 2026-12-06T00:00:00Z.
	V1DeprecationDate = "@1796515200"
	V1DeprecationLink = `<https://adiq.github.io/temotes/#migrating-from-v1>; rel="deprecation"; type="text/html"`
)

// Shared, never-modified header values (len == cap, so an Add by a later
// handler copies instead of writing into them).
var (
	v1Deprecation = []string{V1DeprecationDate}
	v1Link        = []string{V1DeprecationLink}
)

// deprecateV1 adds the deprecation headers to every response under /v1
// (matched case-insensitively, like the v1 routes), errors and rate-limited
// answers included.
func deprecateV1(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; len(p) >= 3 && strings.EqualFold(p[:3], "/v1") && (len(p) == 3 || p[3] == '/') {
			h := w.Header()
			h["Deprecation"] = v1Deprecation
			h["Link"] = v1Link
		}
		next.ServeHTTP(w, r)
	})
}

// skipRateLimit exempts the health endpoints.
func skipRateLimit(r *http.Request) bool {
	return r.URL.Path == "/livez" || r.URL.Path == "/readyz"
}

func writeText(w http.ResponseWriter, status int, body string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", apiutil.NoStore)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// fallback answers requests no route matched.
//
// v1 compatibility: the v1 server matched routes case-insensitively and
// ignored a trailing slash, so such a request under /v1/ is re-dispatched
// once with its path lower-cased and the slash removed. Any other method
// on a v1 path is 404 there too (v1 never answered 405).
//
// Elsewhere, a path that exists for GET answers 405 with Allow, in the
// same JSON error shape (problem+json under /v2/); everything else is 404.
type fallback struct{ mux *http.ServeMux }

func (f *fallback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	lower := strings.ToLower(path)
	if strings.HasPrefix(lower, "/v1/") {
		if norm := strings.TrimSuffix(lower, "/"); norm != path && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			r2 := new(http.Request)
			*r2 = *r
			u := *r.URL
			u.Path, u.RawPath = norm, ""
			r2.URL = &u
			r2.Pattern = ""
			if _, pattern := f.mux.Handler(r2); isV1Pattern(pattern) {
				f.mux.ServeHTTP(w, r2)
				return
			}
		}
		notFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		r2 := new(http.Request)
		*r2 = *r
		r2.Method = http.MethodGet
		if _, pattern := f.mux.Handler(r2); pattern != "" && pattern != "/" && pattern != "/v2/" {
			w.Header().Set("Allow", "GET, HEAD, OPTIONS")
			writeErr(w, r, http.StatusMethodNotAllowed, "Method Not Allowed")
			return
		}
	}
	notFound(w, r)
}

func isV1Pattern(p string) bool {
	for _, x := range v1.Patterns {
		if p == x {
			return true
		}
	}
	return false
}

func notFound(w http.ResponseWriter, r *http.Request) {
	writeErr(w, r, http.StatusNotFound, "Not Found")
}

// writeErr writes {"error":msg}, or an RFC 9457 problem under /v2/.
func writeErr(w http.ResponseWriter, r *http.Request, status int, msg string) {
	w.Header().Set("Cache-Control", apiutil.NoStore)
	if strings.HasPrefix(r.URL.Path, "/v2/") {
		body := `{"title":"` + http.StatusText(status) + `","status":` + strconv.Itoa(status) + `,"detail":"no such route"}`
		h := w.Header()
		h.Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return
	}
	httpx.WriteError(w, status, msg)
}
