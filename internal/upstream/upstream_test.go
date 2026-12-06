package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recObserver struct {
	mu    sync.Mutex
	calls []int
}

func (o *recObserver) ObserveRequest(host string, status int, dur time.Duration, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, status)
}

func newTestClient(opts ...Option) *Client {
	return New(append([]Option{WithRetryBackoff(time.Millisecond)}, opts...)...)
}

func TestGetJSONRetry(t *testing.T) {
	tests := []struct {
		name      string
		statuses  []int // status per attempt; 0 = hijack and drop connection
		post      bool
		idem      bool
		wantCalls int32
		wantCode  int // 0 = success
		wantErr   bool
	}{
		{name: "ok", statuses: []int{200}, wantCalls: 1},
		{name: "503 then ok", statuses: []int{503, 200}, wantCalls: 2},
		{name: "502 twice", statuses: []int{502, 502, 200}, wantCalls: 2, wantCode: 502, wantErr: true},
		{name: "504 then ok", statuses: []int{504, 200}, wantCalls: 2},
		{name: "500 not retried", statuses: []int{500, 200}, wantCalls: 1, wantCode: 500, wantErr: true},
		{name: "404 not retried", statuses: []int{404, 200}, wantCalls: 1, wantCode: 404, wantErr: true},
		{name: "conn drop then ok", statuses: []int{0, 200}, wantCalls: 2},
		{name: "post not retried", statuses: []int{503, 200}, post: true, wantCalls: 1, wantCode: 503, wantErr: true},
		{name: "idempotent post retried", statuses: []int{503, 200}, post: true, idem: true, wantCalls: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(n.Add(1)) - 1
				st := tt.statuses[min(i, len(tt.statuses)-1)]
				if st == 0 {
					hj, _ := w.(http.Hijacker)
					conn, _, _ := hj.Hijack()
					conn.Close()
					return
				}
				w.WriteHeader(st)
				_, _ = w.Write([]byte(`{"v":1}`))
			}))
			defer srv.Close()
			obs := &recObserver{}
			c := newTestClient(WithObserver(obs))
			var out struct{ V int }
			var err error
			if tt.post {
				var opts []CallOption
				if tt.idem {
					opts = append(opts, Idempotent())
				}
				err = c.PostJSON(context.Background(), srv.URL, map[string]string{"q": "x"}, &out, opts...)
			} else {
				err = c.GetJSON(context.Background(), srv.URL, &out)
			}
			if got := n.Load(); got != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", got, tt.wantCalls)
			}
			if len(obs.calls) != int(tt.wantCalls) {
				t.Fatalf("observer saw %d attempts, want %d", len(obs.calls), tt.wantCalls)
			}
			if tt.wantErr != (err != nil) {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantCode != 0 {
				var se *StatusError
				if !errors.As(err, &se) || se.Code != tt.wantCode || se.Host != "127.0.0.1" {
					t.Fatalf("err = %#v, want StatusError %d", err, tt.wantCode)
				}
				if !IsStatus(err, tt.wantCode) {
					t.Fatal("IsStatus false")
				}
			}
			if !tt.wantErr && out.V != 1 {
				t.Fatalf("decoded %+v", out)
			}
		})
	}
}

func TestHeadersAndBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "ua/1" || r.Header.Get("X-Test") != "yes" || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(400)
			return
		}
		buf := make([]byte, 64)
		n, _ := r.Body.Read(buf)
		if string(buf[:n]) != `{"a":"b"}` {
			w.WriteHeader(400)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := newTestClient(WithUserAgent("ua/1"))
	var out struct{ OK bool }
	if err := c.PostJSON(context.Background(), srv.URL, map[string]string{"a": "b"}, &out, WithHeader("X-Test", "yes")); err != nil || !out.OK {
		t.Fatalf("err=%v out=%+v", err, out)
	}
}

func TestBodySizeCap(t *testing.T) {
	big := `{"s":"` + strings.Repeat("x", 2048) + `"}`
	for _, chunked := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if chunked {
				w.(http.Flusher).Flush() // forces chunked encoding, no Content-Length
			}
			_, _ = w.Write([]byte(big))
		}))
		c := newTestClient(WithMaxBodyBytes(1024))
		var out map[string]string
		err := c.GetJSON(context.Background(), srv.URL, &out)
		if !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("chunked=%v: err = %v, want ErrBodyTooLarge", chunked, err)
		}
		c = newTestClient(WithMaxBodyBytes(4096))
		if err := c.GetJSON(context.Background(), srv.URL, &out); err != nil || len(out["s"]) != 2048 {
			t.Fatalf("chunked=%v: within cap: err=%v", chunked, err)
		}
		srv.Close()
	}
}

func TestMalformedJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"broken":`))
	}))
	defer srv.Close()
	var out map[string]any
	if err := newTestClient().GetJSON(context.Background(), srv.URL, &out); err == nil {
		t.Fatal("want decode error")
	}
}

func TestContextCancelAndTimeout(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := newTestClient().GetJSON(ctx, srv.URL, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}

	calls.Store(0)
	start := time.Now()
	err = newTestClient(WithTimeout(50*time.Millisecond)).GetJSON(context.Background(), srv.URL, nil)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("per-request timeout not applied: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("timeouts must not be retried, got %d calls", calls.Load())
	}
}

func TestHostLimit(t *testing.T) {
	var cur, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := cur.Add(1)
		for {
			p := peak.Load()
			if v <= p || peak.CompareAndSwap(p, v) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		cur.Add(-1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	for _, opt := range []Option{WithHostLimit("127.0.0.1", 2), WithDefaultHostLimit(2)} {
		peak.Store(0)
		c := newTestClient(opt)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				if err := c.GetJSON(context.Background(), srv.URL, nil); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if p := peak.Load(); p > 2 || p == 0 {
			t.Fatalf("peak concurrency = %d, want <= 2", p)
		}
	}

	// A full semaphore honours ctx.
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer slow.Close()
	defer close(block)
	c := newTestClient(WithHostLimit("127.0.0.1", 1))
	go func() { _ = c.GetJSON(context.Background(), slow.URL, nil) }()
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := c.GetJSON(ctx, slow.URL, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}
