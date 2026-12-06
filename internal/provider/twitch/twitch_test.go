package twitch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "upstream", "twitch", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeTwitch emulates id.twitch.tv and api.twitch.tv on one server.
type fakeTwitch struct {
	t          *testing.T
	tokenCalls atomic.Int32
	helixCalls atomic.Int32
	revoked    sync.Map // token -> true: helix answers 401
	routes     map[string]route

	mu          sync.Mutex // guards the fields below
	cfg         tokenCfg
	lastQueries []string
}

type tokenCfg struct {
	delay     time.Duration
	status    int    // 0 = 200
	body      string // "" = generated
	expiresIn int
}

func (f *fakeTwitch) setToken(fn func(*tokenCfg)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.cfg)
}

type route struct {
	status int
	body   []byte
}

func (f *fakeTwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/oauth2/token":
		n := f.tokenCalls.Add(1)
		f.mu.Lock()
		cfg := f.cfg
		f.mu.Unlock()
		time.Sleep(cfg.delay)
		if r.Method != http.MethodPost || r.FormValue("grant_type") != "client_credentials" ||
			r.FormValue("client_id") != "cid" || r.FormValue("client_secret") != "secret" {
			w.WriteHeader(400)
			_, _ = w.Write(fixture(f.t, "token_invalid_client.json"))
			return
		}
		if cfg.status != 0 {
			w.WriteHeader(cfg.status)
		}
		if cfg.body != "" {
			_, _ = w.Write([]byte(cfg.body))
			return
		}
		fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":%d,"token_type":"bearer"}`, n, cfg.expiresIn)
		return
	}
	f.helixCalls.Add(1)
	tok, ok := bearer(r)
	if !ok || r.Header.Get("Client-Id") != "cid" {
		w.WriteHeader(401)
		_, _ = w.Write(fixture(f.t, "helix_401.json"))
		return
	}
	if _, bad := f.revoked.Load(tok); bad {
		w.WriteHeader(401)
		_, _ = w.Write(fixture(f.t, "helix_401.json"))
		return
	}
	f.mu.Lock()
	f.lastQueries = append(f.lastQueries, r.URL.RawQuery)
	f.mu.Unlock()
	rt, ok := f.routes[r.URL.Path+"?"+r.URL.RawQuery]
	if !ok {
		rt, ok = f.routes[r.URL.Path]
	}
	if !ok {
		w.WriteHeader(599)
		return
	}
	w.WriteHeader(rt.status)
	_, _ = w.Write(rt.body)
}

func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if len(h) <= len(p) || h[:len(p)] != p {
		return "", false
	}
	return h[len(p):], true
}

func newFake(t *testing.T, routes map[string]route) (*fakeTwitch, *Helix) {
	t.Helper()
	f := &fakeTwitch{t: t, routes: routes, cfg: tokenCfg{expiresIn: 5011271}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := upstream.New(upstream.WithRetryBackoff(time.Millisecond))
	h, err := NewHelix(c, Config{ClientID: "cid", ClientSecret: "secret", HelixURL: srv.URL + "/helix", TokenURL: srv.URL + "/oauth2/token"})
	if err != nil {
		t.Fatal(err)
	}
	return f, h
}

func TestNewHelixRequiresCredentials(t *testing.T) {
	if _, err := NewHelix(upstream.New(), Config{ClientID: "x"}); err == nil {
		t.Fatal("want error without secret")
	}
}

func TestGlobal(t *testing.T) {
	f, h := newFake(t, map[string]route{"/helix/chat/emotes/global": {200, fixture(t, "global_emotes.json")}})
	got, err := NewProvider(h).Global(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 || got[0].Code != "Yagoo" || got[8].Code != ":)" || got[8].ID != "1" {
		t.Fatalf("len=%d first=%q", len(got), got[0].Code)
	}
	y := got[0]
	if y.Provider != emote.Twitch || y.Animated || y.ZeroWidth || len(y.Images) != 6 {
		t.Fatalf("Yagoo = %+v", y)
	}
	want := emote.Image{Scale: 1, Format: emote.FormatPNG, Theme: emote.ThemeLight,
		URL: "https://static-cdn.jtvnw.net/emoticons/v2/emotesv2_de2cc5fc92c645a29d0a4f40a9e7cde5/static/light/1.0"}
	if y.Images[0] != want {
		t.Fatalf("Yagoo[0] = %+v", y.Images[0])
	}
	if last := y.Images[5]; last.Scale != 4 || last.Theme != emote.ThemeDark ||
		last.URL != "https://static-cdn.jtvnw.net/emoticons/v2/emotesv2_de2cc5fc92c645a29d0a4f40a9e7cde5/static/dark/3.0" {
		t.Fatalf("Yagoo[5] = %+v", last)
	}
	// SipTime is static+animated: per scale gif(light,dark) then png(light,dark).
	s := got[1]
	if !s.Animated || len(s.Images) != 12 {
		t.Fatalf("SipTime = %+v", s)
	}
	if im := s.Images[0]; im.Format != emote.FormatGIF || !im.Animated || im.Scale != 1 || im.Theme != emote.ThemeLight ||
		im.URL != "https://static-cdn.jtvnw.net/emoticons/v2/emotesv2_ba5ae4be5c724ca59d649fa713ff0730/animated/light/1.0" {
		t.Fatalf("SipTime[0] = %+v", im)
	}
	if im := s.Images[2]; im.Format != emote.FormatPNG || im.Animated || im.Scale != 1 {
		t.Fatalf("SipTime[2] = %+v", im)
	}
	if f.tokenCalls.Load() != 1 {
		t.Fatalf("token calls = %d", f.tokenCalls.Load())
	}
}

func TestChannel(t *testing.T) {
	f, h := newFake(t, map[string]route{
		"/helix/chat/emotes?broadcaster_id=141981764": {200, fixture(t, "channel_emotes_141981764.json")},
		"/helix/chat/emotes?broadcaster_id=717013":    {200, fixture(t, "channel_emotes_717013.json")},
		"/helix/chat/emotes?broadcaster_id=404":       {404, []byte(`{"error":"Not Found","status":404,"message":""}`)},
	})
	p := NewProvider(h)
	got, err := p.Channel(context.Background(), emote.ChannelRef{Platform: emote.PlatformTwitch, ID: "141981764"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Code != "twitchdevPitchfork" || got[0].ID != "304456832" || !got[1].Animated || got[2].Code != "twitchdevFollow" {
		t.Fatalf("got %+v", got)
	}
	got, err = p.Channel(context.Background(), emote.ChannelRef{ID: "717013"})
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("adiq: %v %v (want empty, no error)", got, err)
	}
	if _, err := p.Channel(context.Background(), emote.ChannelRef{ID: "404"}); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("404: %v", err)
	}
	before := f.helixCalls.Load()
	for _, id := range []string{"", "adiq", "1&x=2"} {
		if _, err := p.Channel(context.Background(), emote.ChannelRef{ID: id}); !errors.Is(err, provider.ErrNotFound) {
			t.Fatalf("%q: %v", id, err)
		}
	}
	if f.helixCalls.Load() != before {
		t.Fatal("invalid ids must not reach Helix")
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"malformed json", 200, `{"data":[`},
		{"wrong shape", 200, `{"data":{"id":1}}`},
		{"500", 500, `{}`},
		{"503 twice", 503, `{}`},
		{"429", 429, `{"error":"Too Many Requests"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, h := newFake(t, map[string]route{
				"/helix/chat/emotes/global": {tt.status, []byte(tt.body)},
				"/helix/chat/emotes":        {tt.status, []byte(tt.body)},
				"/helix/users":              {tt.status, []byte(tt.body)},
			})
			p := NewProvider(h)
			if _, err := p.Global(context.Background()); err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("global: %v", err)
			}
			if _, err := p.Channel(context.Background(), emote.ChannelRef{ID: "1"}); err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("channel: %v", err)
			}
			if _, err := NewUserResolver(h).User(context.Background(), "adiq"); err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("user: %v", err)
			}
		})
	}
}

func TestTokenRefreshOn401(t *testing.T) {
	f, h := newFake(t, map[string]route{"/helix/chat/emotes/global": {200, fixture(t, "global_emotes.json")}})
	p := NewProvider(h)
	if _, err := p.Global(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Twitch revokes tok-1: the next call gets 401, refreshes once, succeeds.
	f.revoked.Store("tok-1", true)
	if _, err := p.Global(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.tokenCalls.Load() != 2 {
		t.Fatalf("token calls = %d, want 2", f.tokenCalls.Load())
	}
	// Persistent 401 (every token revoked): exactly one retry, then error.
	f.revoked.Store("tok-2", true)
	f.revoked.Store("tok-3", true)
	helixBefore := f.helixCalls.Load()
	_, err := p.Global(context.Background())
	if !upstream.IsStatus(err, 401) {
		t.Fatalf("err = %v, want 401", err)
	}
	if n := f.helixCalls.Load() - helixBefore; n != 2 {
		t.Fatalf("helix calls = %d, want 2", n)
	}
}

func TestTokenSingleFlight(t *testing.T) {
	f, h := newFake(t, map[string]route{"/helix/chat/emotes/global": {200, fixture(t, "global_emotes.json")}})
	f.setToken(func(c *tokenCfg) { c.delay = 50 * time.Millisecond })
	p := NewProvider(h)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if _, err := p.Global(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := f.tokenCalls.Load(); n != 1 {
		t.Fatalf("token calls = %d, want 1", n)
	}

	// Concurrent 401s for the same token trigger a single refresh too.
	f.revoked.Store("tok-1", true)
	for range 20 {
		wg.Go(func() {
			if _, err := p.Global(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := f.tokenCalls.Load(); n != 2 {
		t.Fatalf("token calls after revoke = %d, want 2", n)
	}
}

func TestTokenSourceExpiryAndErrors(t *testing.T) {
	f, h := newFake(t, nil)
	ts := h.tokens
	now := time.Unix(1_000_000, 0)
	var mu sync.Mutex
	ts.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	f.setToken(func(c *tokenCfg) { c.expiresIn = 100 })
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "tok-1" {
		t.Fatalf("%q %v", tok, err)
	}
	advance(85 * time.Second) // within lifetime minus 10s early-refresh margin
	if tok, _ := ts.Token(context.Background()); tok != "tok-1" {
		t.Fatalf("token refreshed too early: %q", tok)
	}
	advance(6 * time.Second) // 91s: inside the early-refresh window
	if tok, _ := ts.Token(context.Background()); tok != "tok-2" {
		t.Fatalf("token not refreshed early: %q", tok)
	}

	// Error status and empty tokens are never cached.
	ts.Invalidate("tok-2")
	f.setToken(func(c *tokenCfg) { c.status, c.body = 400, `{"status":400,"message":"invalid client secret"}` })
	if _, err := ts.Token(context.Background()); !upstream.IsStatus(err, 400) {
		t.Fatalf("err = %v", err)
	}
	f.setToken(func(c *tokenCfg) { c.status, c.body = 0, `{"access_token":"","expires_in":100}` })
	if _, err := ts.Token(context.Background()); err == nil {
		t.Fatal("empty token accepted")
	}
	f.setToken(func(c *tokenCfg) { c.body = `{"access_token":` })
	if _, err := ts.Token(context.Background()); err == nil {
		t.Fatal("malformed token response accepted")
	}
	f.setToken(func(c *tokenCfg) { c.body = "" })
	if tok, err := ts.Token(context.Background()); err != nil || tok != "tok-6" {
		t.Fatalf("%q %v", tok, err)
	}
	// Invalidate with a stale token is a no-op.
	ts.Invalidate("tok-2")
	if tok, _ := ts.Token(context.Background()); tok != "tok-6" {
		t.Fatalf("stale invalidate dropped token: %q", tok)
	}
}

func TestTokenWaiterHonoursContext(t *testing.T) {
	f, h := newFake(t, nil)
	f.setToken(func(c *tokenCfg) { c.delay = 300 * time.Millisecond })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := h.tokens.Token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	// The detached fetch still completes and is cached for the next caller.
	tok, err := h.tokens.Token(context.Background())
	if err != nil || tok != "tok-1" || f.tokenCalls.Load() != 1 {
		t.Fatalf("%q %v calls=%d", tok, err, f.tokenCalls.Load())
	}
}

func TestContextCancel(t *testing.T) {
	_, h := newFake(t, map[string]route{"/helix/chat/emotes/global": {200, fixture(t, "global_emotes.json")}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewProvider(h).Global(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestUserResolver(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		wantQuery string // "" = no request expected
		want      User
		wantNF    bool
	}{
		{"login", "adiq", "login=adiq", User{"717013", "adiq", "adiq", "https://static-cdn.jtvnw.net/jtv_user_pictures/adiq-profile_image-9ffbecb81fdacbd8-300x300.png"}, false},
		{"login lower-cased", "TwitchDev", "login=twitchdev", User{ID: "141981764", Login: "twitchdev", DisplayName: "TwitchDev"}, false},
		{"numeric is id", "717013", "id=717013", User{ID: "717013", Login: "adiq"}, false},
		{"leading zeros canonicalised", "000717013", "id=717013", User{ID: "717013", Login: "adiq"}, false},
		{"zero is a login", "0", "login=0", User{}, true},
		{"unknown login", "nobody_here", "login=nobody_here", User{}, true},
		{"too long", "abcdefghijklmnopqrstuvwxyz", "", User{}, true},
		{"empty", "", "", User{}, true},
		{"injection", "adiq&id=1", "", User{}, true},
		{"space", "ad iq", "", User{}, true},
		{"unicode", "ädiq", "", User{}, true},
		{"negative", "-5", "", User{}, true},
	}
	f, h := newFake(t, map[string]route{
		"/helix/users?login=adiq":      {200, fixture(t, "users_717013.json")},
		"/helix/users?id=717013":       {200, fixture(t, "users_717013.json")},
		"/helix/users?login=twitchdev": {200, fixture(t, "users_twitchdev.json")},
		"/helix/users":                 {200, fixture(t, "users_empty.json")},
	})
	r := NewUserResolver(h)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.mu.Lock()
			f.lastQueries = nil
			f.mu.Unlock()
			got, err := r.User(context.Background(), tt.in)
			f.mu.Lock()
			queries := f.lastQueries
			f.mu.Unlock()
			if tt.wantQuery == "" {
				if len(queries) != 0 {
					t.Fatalf("made request %v for invalid input", queries)
				}
			} else if len(queries) != 1 || queries[0] != tt.wantQuery {
				t.Fatalf("queries = %v, want %q", queries, tt.wantQuery)
			}
			if tt.wantNF {
				if !errors.Is(err, provider.ErrNotFound) {
					t.Fatalf("err = %v, want ErrNotFound", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != tt.want.ID || got.Login != tt.want.Login ||
				(tt.want.DisplayName != "" && got.DisplayName != tt.want.DisplayName) ||
				(tt.want.Avatar != "" && got.Avatar != tt.want.Avatar) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
