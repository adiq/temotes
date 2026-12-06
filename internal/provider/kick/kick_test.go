package kick

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "upstream", "kick", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type route struct {
	status int
	ct     string
	body   []byte
}

type fake struct {
	mu      sync.Mutex
	paths   []string
	headers []http.Header
}

func newProvider(t *testing.T, routes map[string]route) (*Provider, *fake) {
	t.Helper()
	f := &fake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.headers = append(f.headers, r.Header.Clone())
		f.mu.Unlock()
		rt, ok := routes[r.URL.Path]
		if !ok {
			rt = route{404, "application/json", fixture(t, "emotes_missing.json")}
		}
		if rt.ct != "" {
			w.Header().Set("Content-Type", rt.ct)
		}
		w.WriteHeader(rt.status)
		_, _ = w.Write(rt.body)
	}))
	t.Cleanup(srv.Close)
	c := upstream.New(upstream.WithRetryBackoff(time.Millisecond))
	return New(c, WithBaseURL(srv.URL+"/")), f
}

func fixtures(t *testing.T) map[string]route {
	return map[string]route{
		"/emotes/xqc":  {200, "application/json", fixture(t, "emotes_xqc.json")},
		"/emotes/kick": {200, "application/json", fixture(t, "emotes_kick.json")},
	}
}

func TestLookup(t *testing.T) {
	p, f := newProvider(t, fixtures(t))
	doc, err := p.Lookup(context.Background(), "xqc")
	if err != nil {
		t.Fatal(err)
	}
	if doc.ID != "676" || doc.Login != "xqc" || doc.DisplayName != "xQc" ||
		doc.Avatar != "https://files.kick.com/images/user/676/profile_image/conversion/931b4e8f-5445-427c-bd82-b473530390cc-thumb.webp" {
		t.Fatalf("doc %+v", doc)
	}
	if len(doc.Emotes) != 25 {
		t.Fatalf("%d channel emotes", len(doc.Emotes))
	}
	want := emote.Emote{ID: "1153261", Code: "xqcLK", Provider: emote.Kick, Images: []emote.Image{
		{Scale: 1, Format: emote.FormatUnknown, URL: "https://files.kick.com/emotes/1153261/fullsize"},
	}}
	got := doc.Emotes[0]
	if got.ID != want.ID || got.Code != want.Code || got.Provider != want.Provider || got.Animated || got.ZeroWidth ||
		len(got.Images) != 1 || got.Images[0] != want.Images[0] {
		t.Fatalf("first emote %+v", got)
	}
	// One request, honest headers only.
	if len(f.paths) != 1 || f.paths[0] != "/emotes/xqc" {
		t.Fatalf("requests %v", f.paths)
	}
	h := f.headers[0]
	if h.Get("User-Agent") != upstream.DefaultUserAgent || h.Get("Accept") != "application/json" || h.Get("Cookie") != "" {
		t.Fatalf("headers %v", h)
	}

	// Channel: same emotes via the ref's slug; mismatched ids and other
	// platforms are not found.
	es, err := p.Channel(context.Background(), emote.ChannelRef{Platform: emote.PlatformKick, ID: "676", Login: "XQC"})
	if err != nil || len(es) != 25 || es[0].Code != "xqcLK" {
		t.Fatalf("channel: %d %v", len(es), err)
	}
	for _, ref := range []emote.ChannelRef{
		{Platform: emote.PlatformKick, ID: "1", Login: "xqc"},
		{Platform: emote.PlatformKick, ID: "676"},
		{Platform: emote.PlatformTwitch, ID: "676", Login: "xqc"},
		{ID: "676", Login: "xqc"},
	} {
		if _, err := p.Channel(context.Background(), ref); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("%+v: %v", ref, err)
		}
	}
}

func TestGlobal(t *testing.T) {
	p, f := newProvider(t, fixtures(t))
	es, err := p.Global(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 64+66 || es[0].Code != "asmonSmash" || es[64].Code != "emojiAngel" {
		t.Fatalf("%d emotes, first %q, 65th %q", len(es), es[0].Code, es[min(64, len(es)-1)].Code)
	}
	for _, e := range es {
		if e.Provider != emote.Kick || len(e.Images) != 1 || e.Images[0].Scale != 1 || e.Images[0].Format != emote.FormatUnknown {
			t.Fatalf("emote %+v", e)
		}
	}
	if len(f.paths) != 1 || f.paths[0] != "/emotes/kick" {
		t.Fatalf("requests %v", f.paths)
	}
	// The global document is not a channel.
	if _, err := p.Lookup(context.Background(), "kick"); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("lookup kick: %v", err)
	}
	// The channel document carries the same globals.
	p2, _ := newProvider(t, map[string]route{"/emotes/kick": {200, "application/json", fixture(t, "emotes_xqc.json")}})
	if es2, err := p2.Global(context.Background()); err != nil || len(es2) != len(es) {
		t.Fatalf("globals from a channel document: %d %v", len(es2), err)
	}
}

func TestNotFound(t *testing.T) {
	p, _ := newProvider(t, fixtures(t))
	if _, err := p.Lookup(context.Background(), "nosuchchannel"); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	// Invalid slugs never reach the upstream.
	p, f := newProvider(t, fixtures(t))
	for _, s := range []string{"", "a/b", "x y", "émote", "../xqc", "a?b", string(make([]byte, 41))} {
		if _, err := p.Lookup(context.Background(), s); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("%q: %v", s, err)
		}
	}
	if len(f.paths) != 0 {
		t.Fatalf("requests %v", f.paths)
	}
}

func TestNormalizeSlug(t *testing.T) {
	for in, want := range map[string]string{"xqc": "xqc", "XQC": "xqc", "adin-ross": "adin-ross", "a_b9": "a_b9"} {
		if got, ok := NormalizeSlug(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "a.b", "a b", "a%20b", "ä", "0123456789012345678901234567890123456789x"} {
		if _, ok := NormalizeSlug(in); ok {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestUpstreamFailures(t *testing.T) {
	html := []byte("<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>challenge</body></html>")
	for name, rt := range map[string]route{
		"403 challenge":  {403, "text/html", html},
		"200 html":       {200, "text/html", html},
		"200 object":     {200, "application/json", []byte(`{"message":"nope"}`)},
		"truncated":      {200, "application/json", []byte(`[{"id":668,"slug":"xqc"`)},
		"empty array":    {200, "application/json", []byte(`[]`)},
		"unknown groups": {200, "application/json", []byte(`[{"foo":1},{"id":"Other","emotes":[]},3,"x",null]`)},
		"500":            {500, "application/json", []byte(`{}`)},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := newProvider(t, map[string]route{"/emotes/xqc": rt, "/emotes/kick": rt})
			if _, err := p.Lookup(context.Background(), "xqc"); err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Errorf("lookup: %v", err)
			}
			if _, err := p.Global(context.Background()); err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Errorf("global: %v", err)
			}
		})
	}
	// A 404 for the global document is a failure, not a cacheable miss.
	p, _ := newProvider(t, map[string]route{})
	if _, err := p.Global(context.Background()); err == nil || errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("global 404: %v", err)
	}
}

func TestMissingGroupsAndOddShapes(t *testing.T) {
	// Channel only (no Global/Emojis), string ids, a malformed emote, a
	// group of an unexpected shape, the user id only on the user object.
	body := []byte(`[
		{"foo":"bar"},
		{"id":"668","slug":"Xqc","emotes":[{"id":"7","name":"a"},{"id":8,"name":""},{"name":"noid"},{"id":9.5,"name":"float"}],"user":{"id":676,"username":"","profile_pic":null}},
		{"id":"Emoji","name":"Emojis","emotes":[{"id":1,"name":"e"}]}
	]`)
	p, _ := newProvider(t, map[string]route{"/emotes/xqc": {200, "application/json", body}, "/emotes/kick": {200, "application/json", body}})
	doc, err := p.Lookup(context.Background(), "xqc")
	if err != nil {
		t.Fatal(err)
	}
	if doc.ID != "676" || doc.Login != "xqc" || doc.DisplayName != "xqc" || doc.Avatar != "" {
		t.Fatalf("doc %+v", doc)
	}
	// Malformed emotes are skipped one by one; the rest of the group stays.
	if len(doc.Emotes) != 1 || doc.Emotes[0].ID != "7" || doc.Emotes[0].Code != "a" {
		t.Fatalf("emotes %+v", doc.Emotes)
	}
	es, err := p.Global(context.Background())
	if err != nil || len(es) != 1 || es[0].Code != "e" {
		t.Fatalf("global with Emojis only: %+v %v", es, err)
	}
}
