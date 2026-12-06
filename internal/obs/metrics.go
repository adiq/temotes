package obs

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const namespace = "temotes"

// Cache lookup results accepted by ObserveCacheLookup. Any other value is
// recorded as "other" to keep label cardinality bounded.
const (
	CacheMemoryHit = "memory_hit" // served from the in-process tier
	CacheStoreHit  = "store_hit"  // served from the shared store (Redis)
	CacheMiss      = "miss"       // loaded from upstream in the foreground
	CacheStale     = "stale"      // served stale, refresh scheduled
	CacheNegative  = "negative"   // cached "not found"
)

// BuildInfo labels the temotes_build_info gauge.
type BuildInfo struct {
	Version  string
	Revision string
}

// Metrics owns a private Prometheus registry (never the global default one)
// and the service's collectors. All Observe* / Request* methods are safe for
// concurrent use and are no-ops on a nil *Metrics, so callers may pass nil
// when metrics are disabled in tests.
type Metrics struct {
	reg     *prometheus.Registry
	handler http.Handler

	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec
	httpInFlight prometheus.Gauge
	httpBytes    *prometheus.HistogramVec

	upstreamRequests *prometheus.CounterVec
	upstreamDuration *prometheus.HistogramVec

	cacheLookups   *prometheus.CounterVec
	cacheRefreshes *prometheus.CounterVec
	cacheLoad      *prometheus.HistogramVec
}

// NewMetrics creates the registry and registers every collector, including
// Go runtime, process and build-info collectors.
func NewMetrics(info BuildInfo) (*Metrics, error) {
	reg := prometheus.NewRegistry()
	m := &Metrics{reg: reg}

	m.httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Subsystem: "http", Name: "requests_total",
		Help: "HTTP requests served, by route pattern, method and status class.",
	}, []string{"route", "method", "code"})
	m.httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Subsystem: "http", Name: "request_duration_seconds",
		Help:    "HTTP request latency by route pattern and method.",
		Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
	}, []string{"route", "method"})
	m.httpInFlight = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Subsystem: "http", Name: "requests_in_flight",
		Help: "HTTP requests currently being served.",
	})
	m.httpBytes = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Subsystem: "http", Name: "response_size_bytes",
		Help:    "HTTP response body bytes written (after compression) by route pattern.",
		Buckets: prometheus.ExponentialBuckets(256, 4, 9), // 256 B .. 16 MiB
	}, []string{"route"})

	m.upstreamRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Subsystem: "upstream", Name: "requests_total",
		Help: "Upstream requests by host and status (HTTP code, or timeout/canceled/error).",
	}, []string{"host", "status"})
	m.upstreamDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Subsystem: "upstream", Name: "request_duration_seconds",
		Help:    "Upstream request latency by host.",
		Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 20},
	}, []string{"host"})

	m.cacheLookups = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Subsystem: "cache", Name: "lookups_total",
		Help: "Cache lookups by cache name and result (memory_hit, store_hit, miss, stale, negative).",
	}, []string{"cache", "result"})
	m.cacheRefreshes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Subsystem: "cache", Name: "refreshes_total",
		Help: "Background cache refreshes by cache name and result (ok, fail).",
	}, []string{"cache", "result"})
	m.cacheLoad = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Subsystem: "cache", Name: "load_duration_seconds",
		Help:    "Time to load a cache entry from its source, by cache name and result (ok, fail).",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 20},
	}, []string{"cache", "result"})

	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Name: "build_info",
		Help: "Build information; constant 1.",
		ConstLabels: prometheus.Labels{
			"version":   orUnknown(info.Version),
			"revision":  orUnknown(info.Revision),
			"goversion": runtime.Version(),
		},
	})
	buildInfo.Set(1)

	for _, c := range []prometheus.Collector{
		m.httpRequests, m.httpDuration, m.httpInFlight, m.httpBytes,
		m.upstreamRequests, m.upstreamDuration,
		m.cacheLookups, m.cacheRefreshes, m.cacheLoad,
		buildInfo,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	} {
		if err := reg.Register(c); err != nil {
			return nil, err
		}
	}

	// promhttp registers its own error counter on the registry; build the
	// handler exactly once so Handler() can never double-register.
	m.handler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		Registry:            reg,
		MaxRequestsInFlight: 4,
		Timeout:             10 * time.Second,
	})
	return m, nil
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// Registry exposes the private registry (for tests and for registering
// extra collectors via Register).
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

// Register adds a collector owned by another component.
func (m *Metrics) Register(c prometheus.Collector) error { return m.reg.Register(c) }

// Handler serves the registry in the Prometheus exposition format.
func (m *Metrics) Handler() http.Handler { return m.handler }

// RequestStarted increments the in-flight gauge (httpx.HTTPMetrics).
func (m *Metrics) RequestStarted() {
	if m == nil {
		return
	}
	m.httpInFlight.Inc()
}

// RequestFinished records a completed request and decrements the in-flight
// gauge (httpx.HTTPMetrics). route must be a ServeMux PATTERN (or a fixed
// placeholder), never a raw path. Unknown methods are folded into OTHER.
func (m *Metrics) RequestFinished(route, method string, status int, bytes int64, dur time.Duration) {
	if m == nil {
		return
	}
	m.httpInFlight.Dec()
	if route == "" {
		route = "unmatched"
	}
	method = normMethod(method)
	m.httpRequests.WithLabelValues(route, method, statusClass(status)).Inc()
	m.httpDuration.WithLabelValues(route, method).Observe(dur.Seconds())
	m.httpBytes.WithLabelValues(route).Observe(float64(bytes))
}

// ObserveUpstream records one upstream HTTP exchange. host must come from a
// fixed set (the provider hosts). With err != nil the status label is
// timeout, canceled or error; otherwise it is the numeric HTTP status.
func (m *Metrics) ObserveUpstream(host string, status int, dur time.Duration, err error) {
	if m == nil {
		return
	}
	m.upstreamRequests.WithLabelValues(host, upstreamStatus(status, err)).Inc()
	m.upstreamDuration.WithLabelValues(host).Observe(dur.Seconds())
}

// ObserveCacheLookup counts a lookup; result is one of the Cache* constants.
// cache is a fixed cache name such as "channel_emotes" (never a channel).
func (m *Metrics) ObserveCacheLookup(cache, result string) {
	if m == nil {
		return
	}
	switch result {
	case CacheMemoryHit, CacheStoreHit, CacheMiss, CacheStale, CacheNegative:
	default:
		result = "other"
	}
	m.cacheLookups.WithLabelValues(cache, result).Inc()
}

// ObserveCacheRefresh counts a background refresh outcome (ok when err is nil).
func (m *Metrics) ObserveCacheRefresh(cache string, err error) {
	if m == nil {
		return
	}
	m.cacheRefreshes.WithLabelValues(cache, okFail(err)).Inc()
}

// ObserveCacheLoad records how long loading an entry from its source took.
func (m *Metrics) ObserveCacheLoad(cache string, dur time.Duration, err error) {
	if m == nil {
		return
	}
	m.cacheLoad.WithLabelValues(cache, okFail(err)).Observe(dur.Seconds())
}

func okFail(err error) string {
	if err != nil {
		return "fail"
	}
	return "ok"
}

func statusClass(code int) string {
	switch {
	case code >= 100 && code < 200:
		return "1xx"
	case code < 300 && code >= 200:
		return "2xx"
	case code < 400 && code >= 300:
		return "3xx"
	case code < 500 && code >= 400:
		return "4xx"
	case code < 600 && code >= 500:
		return "5xx"
	}
	return "other"
}

func upstreamStatus(status int, err error) string {
	if err != nil {
		var ne net.Error
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
			return "timeout"
		case errors.Is(err, context.Canceled):
			return "canceled"
		}
		return "error"
	}
	if status < 100 || status > 599 {
		return "error"
	}
	return strconv.Itoa(status)
}

func normMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// DebugMux returns the mux for the PRIVATE listener (METRICS_ADDR): /metrics
// and net/http/pprof under /debug/pprof/. Never mount it on the public
// listener. m may be nil, in which case only pprof is served.
//
// Note: importing net/http/pprof (stdlib) registers its handlers on
// http.DefaultServeMux at init, so the public server must use its own mux,
// never DefaultServeMux.
func DebugMux(m *Metrics) *http.ServeMux {
	mux := http.NewServeMux()
	if m != nil {
		mux.Handle("GET /metrics", m.Handler())
	}
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}
