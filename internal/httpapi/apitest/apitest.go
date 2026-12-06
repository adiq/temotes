// Package apitest builds the complete public handler for tests, with every
// upstream (Twitch token + Helix, 7TV GraphQL, BTTV, FFZ, Kick) faked by one
// httptest server that answers from the recorded fixtures in
// testdata/upstream. It is used by the httpapi, v1, v2 and cmd tests.
package apitest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/config"
	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi"
	"github.com/adiq/temotes/internal/httpx"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/provider/bttv"
	"github.com/adiq/temotes/internal/provider/ffz"
	"github.com/adiq/temotes/internal/provider/kick"
	"github.com/adiq/temotes/internal/provider/seventv"
	"github.com/adiq/temotes/internal/provider/twitch"
	"github.com/adiq/temotes/internal/service"
	"github.com/adiq/temotes/internal/store"
	"github.com/adiq/temotes/internal/upstream"
)

// Fake Twitch application credentials accepted by the fake token endpoint.
const (
	ClientID     = "cid"
	ClientSecret = "secret"
)

// RepoRoot returns the module root (the directory holding go.mod).
func RepoRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the working directory")
		}
		dir = parent
	}
}

// Upstream fakes every provider API on one server. Paths:
//
//	/twitch/oauth2/token, /twitch/helix/...   Twitch
//	/7tv/gql                                  7TV v4 GraphQL
//	/bttv/3/...                               BetterTTV
//	/ffz/v1/...                               FrankerFaceZ
//	/kick/emotes/{slug}                       Kick (experimental)
//
// 7TV channel fixtures are seventv/v4_channel_<twitch id>.json, and
// seventv/v4_channel_kick_<kick user id>.json for KICK connections (the
// recorded xQc set, trimmed to its first 12 emotes).
type Upstream struct {
	Server *httptest.Server
	dir    string

	mu        sync.Mutex
	failing   map[string]bool   // provider name -> answer 503
	gates     map[string]*gate  // provider name -> block until released
	overrides map[string][]byte // fixture path -> body
	hits      map[string]*atomic.Int64
}

// NewUpstream starts the fake upstream server; it is closed with t.
func NewUpstream(t testing.TB) *Upstream {
	t.Helper()
	u := &Upstream{
		dir:       filepath.Join(RepoRoot(t), "testdata", "upstream"),
		failing:   map[string]bool{},
		gates:     map[string]*gate{},
		overrides: map[string][]byte{},
		hits:      map[string]*atomic.Int64{},
	}
	for _, p := range []string{"twitch", "7tv", "bttv", "ffz", "kick"} {
		u.hits[p] = &atomic.Int64{}
	}
	u.Server = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.Server.Close)
	return u
}

// SetFailing makes every request to provider p answer 503 (or restores it).
func (u *Upstream) SetFailing(p emote.Provider, fail bool) {
	u.mu.Lock()
	u.failing[string(p)] = fail
	u.mu.Unlock()
}

type gate struct {
	entered chan struct{}
	release chan struct{}
}

// Block makes requests to provider p wait until release is called. entered
// receives one value per request that started waiting.
func (u *Upstream) Block(p emote.Provider) (entered <-chan struct{}, release func()) {
	g := &gate{entered: make(chan struct{}, 64), release: make(chan struct{})}
	u.mu.Lock()
	u.gates[string(p)] = g
	u.mu.Unlock()
	var once sync.Once
	return g.entered, func() {
		once.Do(func() {
			u.mu.Lock()
			delete(u.gates, string(p))
			u.mu.Unlock()
			close(g.release)
		})
	}
}

// Override replaces a fixture (path relative to testdata/upstream, e.g.
// "bttv/global.json"); nil restores it.
func (u *Upstream) Override(fixture string, body []byte) {
	u.mu.Lock()
	if body == nil {
		delete(u.overrides, fixture)
	} else {
		u.overrides[fixture] = body
	}
	u.mu.Unlock()
}

// Hits is the number of requests provider p received.
func (u *Upstream) Hits(p emote.Provider) int64 { return u.hits[string(p)].Load() }

func (u *Upstream) fixture(name string) ([]byte, bool) {
	u.mu.Lock()
	b, ok := u.overrides[name]
	u.mu.Unlock()
	if ok {
		return b, true
	}
	b, err := os.ReadFile(filepath.Join(u.dir, filepath.FromSlash(name)))
	return b, err == nil
}

func (u *Upstream) serve(w http.ResponseWriter, r *http.Request) {
	prov, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if c := u.hits[prov]; c != nil {
		c.Add(1)
	}
	u.mu.Lock()
	fail := u.failing[prov]
	g := u.gates[prov]
	u.mu.Unlock()
	if g != nil {
		select {
		case g.entered <- struct{}{}:
		default:
		}
		select {
		case <-g.release:
		case <-r.Context().Done():
			return
		}
	}
	if fail {
		http.Error(w, `{"error":"unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	switch prov {
	case "twitch":
		u.twitch(w, r, "/"+rest)
	case "7tv":
		u.seventv(w, r)
	case "bttv":
		u.simple(w, "bttv", strings.TrimPrefix("/"+rest, "/3"), map[string]string{
			"/cached/emotes/global": "global.json",
		}, "/cached/users/twitch/", "channel_%s.json", "channel_missing.json")
	case "ffz":
		u.simple(w, "ffz", strings.TrimPrefix("/"+rest, "/v1"), map[string]string{
			"/set/global": "global.json",
		}, "/room/id/", "room_%s.json", "room_missing.json")
	case "kick":
		u.simple(w, "kick", "/"+rest, nil, "/emotes/", "emotes_%s.json", "emotes_missing.json")
	default:
		http.NotFound(w, r)
	}
}

func (u *Upstream) write(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	status := http.StatusOK
	// Recorded error bodies carry their status ({"status":404,...}).
	var probe struct {
		Status int `json:"status"`
	}
	if json.Unmarshal(body, &probe) == nil && probe.Status >= 400 {
		status = probe.Status
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (u *Upstream) simple(w http.ResponseWriter, dir, path string, static map[string]string, chanPrefix, chanFile, missing string) {
	if f, ok := static[path]; ok {
		b, _ := u.fixture(dir + "/" + f)
		u.write(w, b)
		return
	}
	if id, ok := strings.CutPrefix(path, chanPrefix); ok {
		if b, ok := u.fixture(dir + "/" + strings.Replace(chanFile, "%s", id, 1)); ok {
			u.write(w, b)
			return
		}
		b, _ := u.fixture(dir + "/" + missing)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(b)
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

func (u *Upstream) seventv(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || json.Unmarshal(body, &req) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if id, ok := req.Variables["id"].(string); ok {
		name := "seventv/v4_channel_" + id + ".json"
		if req.Variables["platform"] == "KICK" {
			name = "seventv/v4_channel_kick_" + id + ".json"
		}
		if b, ok := u.fixture(name); ok {
			u.write(w, b)
			return
		}
		b, _ := u.fixture("seventv/v4_channel_missing.json")
		u.write(w, b)
		return
	}
	b, _ := u.fixture("seventv/v4_global.json")
	u.write(w, b)
}

func (u *Upstream) twitch(w http.ResponseWriter, r *http.Request, path string) {
	if path == "/oauth2/token" {
		if r.Method != http.MethodPost || r.FormValue("client_id") != ClientID || r.FormValue("client_secret") != ClientSecret {
			b, _ := u.fixture("twitch/token_invalid_client.json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(b)
			return
		}
		b, _ := u.fixture("twitch/token.json")
		u.write(w, b)
		return
	}
	helix, ok := strings.CutPrefix(path, "/helix")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Client-Id") != ClientID || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		b, _ := u.fixture("twitch/helix_401.json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write(b)
		return
	}
	q := r.URL.Query()
	switch helix {
	case "/users":
		name := "users_empty.json"
		switch {
		case q.Get("id") == "717013", q.Get("login") == "adiq":
			name = "users_717013.json"
		case q.Get("id") == "141981764", q.Get("login") == "twitchdev":
			name = "users_twitchdev.json"
		}
		b, _ := u.fixture("twitch/" + name)
		u.write(w, b)
	case "/chat/emotes/global":
		b, _ := u.fixture("twitch/global_emotes.json")
		u.write(w, b)
	case "/chat/emotes":
		if b, ok := u.fixture("twitch/channel_emotes_" + q.Get("broadcaster_id") + ".json"); ok {
			u.write(w, b)
			return
		}
		u.write(w, []byte(`{"data":[],"template":"https://static-cdn.jtvnw.net/emoticons/v2/{{id}}/{{format}}/{{theme_mode}}/{{scale}}"}`))
	default:
		http.NotFound(w, r)
	}
}

// Providers builds the real providers pointed at the fake upstream, plus
// the Twitch user resolver: the four stable ones and, with withKick, the
// experimental Kick provider last (as cmd/temotes registers them).
func (u *Upstream) Providers(t testing.TB, c *upstream.Client, withKick bool) (*provider.Registry, *twitch.UserResolver) {
	t.Helper()
	base := u.Server.URL
	helix, err := twitch.NewHelix(c, twitch.Config{
		ClientID: ClientID, ClientSecret: ClientSecret,
		HelixURL: base + "/twitch/helix", TokenURL: base + "/twitch/oauth2/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	regs := []provider.Registration{
		{Provider: twitch.NewProvider(helix)},
		{Provider: seventv.New(c, seventv.WithEndpoint(base+"/7tv/gql"))},
		{Provider: bttv.New(c, bttv.WithBaseURL(base+"/bttv/3"))},
		{Provider: ffz.New(c, ffz.WithBaseURL(base+"/ffz/v1"))},
	}
	if withKick {
		regs = append(regs, provider.Registration{Provider: kick.New(c, kick.WithBaseURL(base+"/kick")), Experimental: true})
	}
	reg, err := provider.NewRegistryOf(regs...)
	if err != nil {
		t.Fatal(err)
	}
	return reg, twitch.NewUserResolver(helix)
}

// Resolver adapts a Twitch user resolver to service.Options.Resolve.
func Resolver(r *twitch.UserResolver) func(ctx context.Context, s string) (service.User, error) {
	return func(ctx context.Context, s string) (service.User, error) {
		u, err := r.User(ctx, s)
		if err != nil {
			return service.User{}, err
		}
		return service.User{Platform: emote.PlatformTwitch, ID: u.ID, Login: u.Login, DisplayName: u.DisplayName, Avatar: u.Avatar}, nil
	}
}

// FakeClock is a settable clock.
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewFakeClock starts at a fixed instant.
func NewFakeClock() *FakeClock { return &FakeClock{now: time.Unix(1_800_000_000, 0)} }

// Now implements cache.Clock.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// Options configures New.
type Options struct {
	// Env overrides configuration variables (defaults: fake Twitch
	// credentials, rate limiting off).
	Env map[string]string
	// Store is the shared tier (nil: none).
	Store store.Store
	// Clock, when set, drives cache freshness.
	Clock *FakeClock
	// FailureCooldown for the caches (default: disabled, so tests can flip
	// a provider back without waiting).
	FailureCooldown time.Duration
}

// Env is a complete test server.
type Env struct {
	Upstream  *Upstream
	Config    config.Config
	Service   *service.Service
	Responses *service.ResponseCache
	Handler   http.Handler
}

// Config loads a configuration from env (plus fake Twitch credentials).
func Config(t testing.TB, env map[string]string) config.Config {
	t.Helper()
	vars := map[string]string{
		"TWITCH_CLIENT_ID":     ClientID,
		"TWITCH_CLIENT_SECRET": ClientSecret,
		"RATE_LIMIT_ENABLED":   "false",
	}
	for k, v := range env {
		vars[k] = v
	}
	cfg, err := config.Load(func(k string) string { return vars[k] }, func(string) ([]byte, error) {
		return nil, os.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// New builds the full handler over a fresh fake upstream.
func New(t testing.TB, o Options) *Env {
	t.Helper()
	e := &Env{Upstream: NewUpstream(t), Config: Config(t, o.Env)}
	client := upstream.New(upstream.WithTimeout(5*time.Second), upstream.WithRetryBackoff(time.Millisecond))
	reg, users := e.Upstream.Providers(t, client, e.Config.KickEnabled)
	cooldown := o.FailureCooldown
	if cooldown == 0 {
		cooldown = -1
	}
	opts := service.Options{
		Registry:        reg,
		Resolve:         Resolver(users),
		Encoders:        httpapi.Encoders(),
		Cache:           e.Config.Cache,
		Store:           o.Store,
		JitterFraction:  -1,
		FailureCooldown: cooldown,
	}
	if o.Clock != nil {
		opts.Clock = o.Clock
	}
	svc, err := service.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	comp, err := httpx.NewCompressor(httpx.CompressOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := service.NewResponseCache(32<<20, comp.Precompress)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rc.Close)
	var pinger httpapi.Pinger
	if o.Store != nil {
		pinger = o.Store
	}
	h, err := httpapi.New(httpapi.Options{
		Config: e.Config, Service: svc, Responses: rc, Compressor: comp, Store: pinger, Version: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.Service, e.Responses, e.Handler = svc, rc, h
	return e
}

// Do serves one request through the handler.
func (e *Env) Do(t testing.TB, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.Handler.ServeHTTP(w, r)
	return w
}

// Get is Do with GET and no headers.
func (e *Env) Get(t testing.TB, target string) *httptest.ResponseRecorder {
	t.Helper()
	return e.Do(t, http.MethodGet, target, nil)
}
