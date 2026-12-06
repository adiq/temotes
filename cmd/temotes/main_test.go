package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apitest"
)

// syncBuffer is a goroutine-safe bytes.Buffer.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testEnv(vars map[string]string) (env, *syncBuffer, *syncBuffer) {
	out, errOut := &syncBuffer{}, &syncBuffer{}
	return env{
		getenv:   func(k string) string { return vars[k] },
		readFile: func(string) ([]byte, error) { return nil, os.ErrNotExist },
		stdout:   out,
		stderr:   errOut,
	}, out, errOut
}

type server struct {
	public, metrics string
	up              *apitest.Upstream
	cancel          context.CancelFunc
	done            chan int
	stderr          *syncBuffer
}

// start runs `temotes serve` against a fake upstream and waits until both
// listeners are bound.
func start(t *testing.T, extra map[string]string) *server {
	t.Helper()
	up := apitest.NewUpstream(t)
	vars := map[string]string{
		"SERVER_ADDR":          "127.0.0.1:0",
		"METRICS_ADDR":         "127.0.0.2:0",
		"TWITCH_CLIENT_ID":     apitest.ClientID,
		"TWITCH_CLIENT_SECRET": apitest.ClientSecret,
		"SHUTDOWN_TIMEOUT":     "10",
		"LOG_LEVEL":            "warn",
	}
	for k, v := range extra {
		vars[k] = v
	}
	e, _, errOut := testEnv(vars)
	addrs := make(chan [2]string, 1)
	base := up.Server.URL
	e.hooks = serveHooks{
		helixURL:   base + "/twitch/helix",
		tokenURL:   base + "/twitch/oauth2/token",
		sevenTVURL: base + "/7tv/gql",
		bttvURL:    base + "/bttv/3",
		ffzURL:     base + "/ffz/v1",
		kickURL:    base + "/kick",
		ready:      func(p, m string) { addrs <- [2]string{p, m} },
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &server{up: up, cancel: cancel, done: make(chan int, 1), stderr: errOut}
	go func() { s.done <- run(ctx, []string{"serve"}, e) }()
	select {
	case a := <-addrs:
		s.public, s.metrics = "http://"+a[0], "http://"+a[1]
	case code := <-s.done:
		cancel()
		t.Fatalf("serve exited with %d before becoming ready:\n%s", code, errOut)
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("server did not become ready")
	}
	t.Cleanup(func() {
		s.cancel()
		select {
		case <-s.done:
		case <-time.After(15 * time.Second):
			t.Error("server did not stop")
		}
	})
	return s
}

func (s *server) stop(t *testing.T) int {
	t.Helper()
	s.cancel()
	select {
	case code := <-s.done:
		s.done <- code // for Cleanup
		return code
	case <-time.After(15 * time.Second):
		t.Fatal("server did not stop")
		return -1
	}
}

var client = &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}

func get(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(apitest.RepoRoot(t), "testdata", "golden", "v1", name))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimRight(b, "\n")
}

func TestServeEndToEnd(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra func(t *testing.T) map[string]string
	}{
		{"memory", func(*testing.T) map[string]string { return nil }},
		{"redis", func(t *testing.T) map[string]string {
			return map[string]string{"REDIS_ADDR": miniredis.RunT(t).Addr()}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := start(t, tc.extra(t))

			for _, p := range []string{"/livez", "/readyz"} {
				resp, body := get(t, s.public+p)
				if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("%s: %d %q %s", p, resp.StatusCode, resp.Header.Get("Cache-Control"), body)
				}
			}

			// v1 is byte-identical to the pinned golden, twice (second
			// from the caches).
			for range 2 {
				resp, body := get(t, s.public+"/v1/channel/adiq/emotes/all")
				if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("v1: %d %v", resp.StatusCode, resp.Header)
				}
				if want := golden(t, "local_channel_adiq_emotes_all.json"); !bytes.Equal(body, want) {
					t.Fatalf("v1 body differs from golden:\n got %.200s\nwant %.200s", body, want)
				}
			}

			resp, body := get(t, s.public+"/v2/channels/adiq/emotes/all")
			if resp.StatusCode != 200 {
				t.Fatalf("v2: %d %s", resp.StatusCode, body)
			}
			var list struct {
				Channel struct {
					ID string `json:"id"`
				} `json:"channel"`
				Providers []struct{ Name, Status string } `json:"providers"`
				Emotes    []json.RawMessage               `json:"emotes"`
			}
			if err := json.Unmarshal(body, &list); err != nil {
				t.Fatal(err)
			}
			if list.Channel.ID != "717013" || len(list.Providers) != 4 || len(list.Emotes) == 0 {
				t.Fatalf("v2 list: %+v (%d emotes)", list.Providers, len(list.Emotes))
			}

			// Kick (experimental): one upstream request for the channel and
			// its emotes, none when warm; Kick is not pre-warmed.
			kickBefore := s.up.Hits(emote.Kick)
			for range 2 {
				resp, body = get(t, s.public+"/v2/channels/kick/xqc/emotes/kick,7tv")
				var kl struct {
					Channel   struct{ ID, Platform string } `json:"channel"`
					Providers []struct {
						Name, Status string
						Count        int
					} `json:"providers"`
				}
				if err := json.Unmarshal(body, &kl); err != nil || resp.StatusCode != 200 {
					t.Fatalf("kick: %d %v %.200s", resp.StatusCode, err, body)
				}
				if kl.Channel.ID != "676" || kl.Channel.Platform != "kick" || len(kl.Providers) != 2 ||
					kl.Providers[0].Status != "ok" || kl.Providers[0].Count != 25 || kl.Providers[1].Status != "ok" {
					t.Fatalf("kick list: %+v", kl)
				}
			}
			if n := s.up.Hits(emote.Kick) - kickBefore; n != 1 || kickBefore != 0 {
				t.Fatalf("kick upstream requests: %d before, %d for the requests", kickBefore, n)
			}
			if resp, body := get(t, s.public+"/v2/providers"); !bytes.Contains(body, []byte(`{"name":"kick","experimental":true}`)) {
				t.Fatalf("providers: %d %s", resp.StatusCode, body)
			}

			resp, body = get(t, s.public+"/v2/openapi.json")
			if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"openapi"`)) {
				t.Fatalf("openapi: %d", resp.StatusCode)
			}

			resp, body = get(t, s.metrics+"/metrics")
			if resp.StatusCode != 200 {
				t.Fatalf("metrics: %d", resp.StatusCode)
			}
			for _, m := range []string{"temotes_http_requests_total", "temotes_upstream_requests_total", "temotes_cache_lookups_total", "temotes_build_info"} {
				if !bytes.Contains(body, []byte(m)) {
					t.Errorf("metrics lack %s", m)
				}
			}
			// The metrics listener is private: the public one does not serve it.
			if resp, _ := get(t, s.public+"/metrics"); resp.StatusCode != 404 {
				t.Errorf("public /metrics: %d", resp.StatusCode)
			}

			// healthcheck subcommand against the running server.
			he, _, _ := testEnv(nil)
			if code := run(context.Background(), []string{"healthcheck", "-url", s.public + "/readyz"}, he); code != 0 {
				t.Errorf("healthcheck: %d", code)
			}

			if code := s.stop(t); code != 0 {
				t.Fatalf("exit %d:\n%s", code, s.stderr)
			}
			if code := run(context.Background(), []string{"healthcheck", "-url", s.public + "/readyz", "-timeout", "1s"}, he); code != 1 {
				t.Errorf("healthcheck after stop: %d", code)
			}
		})
	}
}

// TestServeKickDisabled: KICK_ENABLED=false registers neither the Kick
// provider nor the platform.
func TestServeKickDisabled(t *testing.T) {
	s := start(t, map[string]string{"KICK_ENABLED": "false"})
	if resp, body := get(t, s.public+"/v2/providers"); resp.StatusCode != 200 || bytes.Contains(body, []byte("kick")) {
		t.Fatalf("providers: %d %s", resp.StatusCode, body)
	}
	if resp, _ := get(t, s.public+"/v2/channels/kick/xqc"); resp.StatusCode != 404 {
		t.Fatalf("kick channel: %d", resp.StatusCode)
	}
	if resp, _ := get(t, s.public+"/v2/global/emotes/kick"); resp.StatusCode != 400 {
		t.Fatalf("kick provider: %d", resp.StatusCode)
	}
	if n := s.up.Hits(emote.Kick); n != 0 {
		t.Fatalf("%d kick requests", n)
	}
}

// TestGracefulShutdown: a request in flight when the signal arrives
// completes; readiness flips to 503 while draining.
func TestGracefulShutdown(t *testing.T) {
	s := start(t, nil)
	// Let the warmer's initial global loads finish (this request joins
	// them), so the only BTTV request blocked below is ours.
	if resp, _ := get(t, s.public+"/v1/global/emotes/all"); resp.StatusCode != 200 {
		t.Fatalf("global: %d", resp.StatusCode)
	}
	entered, release := s.up.Block(emote.BTTV)
	defer release()

	type result struct {
		code int
		body []byte
		err  error
	}
	res := make(chan result, 1)
	go func() {
		resp, err := client.Get(s.public + "/v1/channel/22484632/emotes/bttv")
		if err != nil {
			res <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		res <- result{resp.StatusCode, b, err}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("request never reached the upstream")
	}

	s.cancel()
	// While draining, new connections are refused or readiness is 503.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := client.Get(s.public + "/readyz")
		if err != nil {
			break // listener closed
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusServiceUnavailable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("readyz still %d while draining", resp.StatusCode)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case code := <-s.done:
		s.done <- code
		release()
		r := <-res
		t.Fatalf("server exited (%d) with a request in flight; request got %d %v %.100s\n%s", code, r.code, r.err, r.body, s.stderr)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	r := <-res
	if r.err != nil || r.code != 200 {
		t.Fatalf("in-flight request: %d %v", r.code, r.err)
	}
	if want := golden(t, "local_channel_22484632_emotes_bttv.json"); !bytes.Equal(r.body, want) {
		t.Fatalf("in-flight body differs from golden")
	}
	select {
	case code := <-s.done:
		s.done <- code
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, s.stderr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop after the request finished")
	}
}

func TestServeErrors(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		e, _, errOut := testEnv(map[string]string{"SERVER_ADDR": "127.0.0.1:0"})
		if code := run(context.Background(), nil, e); code != 2 {
			t.Fatalf("missing credentials: exit %d", code)
		}
		if !strings.Contains(errOut.String(), "TWITCH_CLIENT_ID") {
			t.Fatalf("stderr: %s", errOut)
		}
	})
	t.Run("redis unreachable", func(t *testing.T) {
		mr := miniredis.RunT(t)
		addr := mr.Addr()
		mr.Close()
		e, _, errOut := testEnv(map[string]string{
			"SERVER_ADDR":          "127.0.0.1:0",
			"TWITCH_CLIENT_ID":     "x",
			"TWITCH_CLIENT_SECRET": "y",
			"REDIS_ADDR":           addr,
		})
		if code := run(context.Background(), []string{"serve"}, e); code != 1 {
			t.Fatalf("exit %d", code)
		}
		if !strings.Contains(errOut.String(), "redis") {
			t.Fatalf("stderr: %s", errOut)
		}
	})
	t.Run("serve args", func(t *testing.T) {
		e, _, _ := testEnv(nil)
		if code := run(context.Background(), []string{"serve", "extra"}, e); code != 2 {
			t.Fatalf("exit %d", code)
		}
	})
	t.Run("unknown command", func(t *testing.T) {
		e, _, _ := testEnv(nil)
		if code := run(context.Background(), []string{"bogus"}, e); code != 2 {
			t.Fatalf("exit %d", code)
		}
	})
}

func TestOpenAPICommand(t *testing.T) {
	e, out, _ := testEnv(map[string]string{"PUBLIC_BASE_URL": "https://emotes.example/"})
	if code := run(context.Background(), []string{"openapi"}, e); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var doc struct {
		OpenAPI string                    `json:"openapi"`
		Servers []struct{ URL string }    `json:"servers"`
		Paths   map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.") || len(doc.Servers) != 1 || doc.Servers[0].URL != "https://emotes.example" {
		t.Fatalf("doc: %s %+v", doc.OpenAPI, doc.Servers)
	}
	for _, p := range []string{"/v2/channels/{channel}/emotes/{providers}", "/v2/channels/{platform}/{channel}/emotes/{providers}"} {
		if _, ok := doc.Paths[p]; !ok {
			t.Fatalf("paths: %v", doc.Paths)
		}
	}

	file := filepath.Join(t.TempDir(), "openapi.yaml")
	e, out, _ = testEnv(nil)
	if code := run(context.Background(), []string{"openapi", "-format", "yaml", "-o", file}, e); code != 0 {
		t.Fatalf("exit %d", code)
	}
	b, err := os.ReadFile(file)
	if err != nil || !bytes.Contains(b, []byte("\nopenapi: 3.")) || out.String() != "" {
		t.Fatalf("yaml: %v %.40q", err, b)
	}
	if code := run(context.Background(), []string{"openapi", "-format", "xml"}, e); code != 2 {
		t.Fatalf("bad format: exit %d", code)
	}
}

func TestVersionAndHelp(t *testing.T) {
	version, revision = "v9.9.9", "abc123"
	t.Cleanup(func() { version, revision = "", "" })
	e, out, _ := testEnv(nil)
	if code := run(context.Background(), []string{"version"}, e); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(out.String(), "temotes v9.9.9 (revision abc123, go") {
		t.Fatalf("version: %q", out)
	}
	e, out, _ = testEnv(nil)
	if code := run(context.Background(), []string{"help"}, e); code != 0 || !strings.Contains(out.String(), "healthcheck") {
		t.Fatalf("help: %d %q", code, out)
	}
}

func TestDefaultHealthURL(t *testing.T) {
	for in, want := range map[string]string{
		"":              "http://127.0.0.1:5000/readyz",
		"0.0.0.0:8080":  "http://127.0.0.1:8080/readyz",
		":7000":         "http://127.0.0.1:7000/readyz",
		"[::]:7000":     "http://127.0.0.1:7000/readyz",
		"10.0.0.5:7000": "http://10.0.0.5:7000/readyz",
	} {
		got, err := defaultHealthURL(func(k string) string {
			if k == "SERVER_ADDR" {
				return in
			}
			return ""
		})
		if err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := defaultHealthURL(func(string) string { return "nope" }); err == nil {
		t.Error("bad SERVER_ADDR accepted")
	}
}
