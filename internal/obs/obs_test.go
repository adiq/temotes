package obs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	l, err := NewLogger("WARN", "json", &buf)
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hidden")
	l.Warn("shown", "k", "v")
	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, `"msg":"shown"`) || !strings.Contains(out, `"k":"v"`) {
		t.Fatalf("json output %q", out)
	}

	buf.Reset()
	l, err = NewLogger("debug", "text", &buf)
	if err != nil {
		t.Fatal(err)
	}
	l.Debug("dbg")
	if !strings.Contains(buf.String(), "level=DEBUG msg=dbg") {
		t.Fatalf("text output %q", buf.String())
	}

	if _, err := NewLogger("loud", "json", io.Discard); err == nil {
		t.Error("bad level accepted")
	}
	if _, err := NewLogger("info", "xml", io.Discard); err == nil {
		t.Error("bad format accepted")
	}
}

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != 200 {
		t.Fatalf("scrape status %d", rec.Code)
	}
	return rec.Body.String()
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestMetrics(t *testing.T) {
	m, err := NewMetrics(BuildInfo{Version: "v2.0.0", Revision: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	m.RequestStarted()
	m.RequestStarted()
	m.RequestFinished("GET /v1/global/emotes/{services}", "GET", 200, 1234, 5*time.Millisecond)
	m.RequestFinished("", "BREW", 404, 10, time.Millisecond)

	m.ObserveUpstream("api.7tv.app", 200, 100*time.Millisecond, nil)
	m.ObserveUpstream("api.7tv.app", 0, time.Second, context.DeadlineExceeded)
	m.ObserveUpstream("api.7tv.app", 0, time.Second, timeoutErr{})
	m.ObserveUpstream("api.7tv.app", 0, time.Second, context.Canceled)
	m.ObserveUpstream("api.7tv.app", 0, time.Second, errors.New("boom"))

	m.ObserveCacheLookup("channel_emotes", CacheMemoryHit)
	m.ObserveCacheLookup("channel_emotes", "someone's channel name")
	m.ObserveCacheRefresh("channel_emotes", nil)
	m.ObserveCacheRefresh("channel_emotes", errors.New("x"))
	m.ObserveCacheLoad("channel_emotes", 20*time.Millisecond, nil)

	out := scrape(t, m.Handler())
	for _, want := range []string{
		`temotes_http_requests_total{code="2xx",method="GET",route="GET /v1/global/emotes/{services}"} 1`,
		`temotes_http_requests_total{code="4xx",method="OTHER",route="unmatched"} 1`,
		`temotes_http_requests_in_flight 0`,
		`temotes_http_request_duration_seconds_count{method="GET",route="GET /v1/global/emotes/{services}"} 1`,
		`temotes_http_response_size_bytes_sum{route="GET /v1/global/emotes/{services}"} 1234`,
		`temotes_upstream_requests_total{host="api.7tv.app",status="200"} 1`,
		`temotes_upstream_requests_total{host="api.7tv.app",status="timeout"} 2`,
		`temotes_upstream_requests_total{host="api.7tv.app",status="canceled"} 1`,
		`temotes_upstream_requests_total{host="api.7tv.app",status="error"} 1`,
		`temotes_upstream_request_duration_seconds_count{host="api.7tv.app"} 5`,
		`temotes_cache_lookups_total{cache="channel_emotes",result="memory_hit"} 1`,
		`temotes_cache_lookups_total{cache="channel_emotes",result="other"} 1`,
		`temotes_cache_refreshes_total{cache="channel_emotes",result="ok"} 1`,
		`temotes_cache_refreshes_total{cache="channel_emotes",result="fail"} 1`,
		`temotes_cache_load_duration_seconds_count{cache="channel_emotes",result="ok"} 1`,
		`temotes_build_info{goversion="go`,
		`revision="abc",version="v2.0.0"} 1`,
		`go_goroutines`,
		`process_`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("scrape missing %s", want)
		}
	}

	// Two independent instances must not collide (no global registry).
	if _, err := NewMetrics(BuildInfo{}); err != nil {
		t.Fatalf("second instance: %v", err)
	}
}

func TestNilMetricsIsNoop(t *testing.T) {
	var m *Metrics
	m.RequestStarted()
	m.RequestFinished("r", "GET", 200, 1, time.Second)
	m.ObserveUpstream("h", 200, time.Second, nil)
	m.ObserveCacheLookup("c", CacheMiss)
	m.ObserveCacheRefresh("c", nil)
	m.ObserveCacheLoad("c", time.Second, nil)
}

func TestDebugMux(t *testing.T) {
	m, err := NewMetrics(BuildInfo{})
	if err != nil {
		t.Fatal(err)
	}
	mux := DebugMux(m)
	if !strings.Contains(scrape(t, mux), "temotes_build_info") {
		t.Error("/metrics not served")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/debug/pprof/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "goroutine") {
		t.Errorf("pprof index: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/debug/pprof/goroutine?debug=1", nil))
	if rec.Code != 200 {
		t.Errorf("pprof goroutine: %d", rec.Code)
	}
}
