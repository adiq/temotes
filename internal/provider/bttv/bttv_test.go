package bttv

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "upstream", "bttv", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// route maps request paths to (status, body).
type route struct {
	status int
	body   []byte
}

func newProvider(t *testing.T, routes map[string]route, calls *atomic.Int32) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		rt, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(599)
			return
		}
		w.WriteHeader(rt.status)
		_, _ = w.Write(rt.body)
	}))
	t.Cleanup(srv.Close)
	c := upstream.New(upstream.WithRetryBackoff(time.Millisecond))
	return New(c, WithBaseURL(srv.URL+"/3/"))
}

func twitch(id string) emote.ChannelRef {
	return emote.ChannelRef{Platform: emote.PlatformTwitch, ID: id}
}

func TestGlobal(t *testing.T) {
	p := newProvider(t, map[string]route{"/3/cached/emotes/global": {200, fixture(t, "global.json")}}, nil)
	got, err := p.Global(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 65 || got[0].Code != ":tf:" || got[64].Code != "s!" {
		t.Fatalf("len=%d first=%q last=%q", len(got), got[0].Code, got[len(got)-1].Code)
	}
	tf := got[0]
	want := []emote.Image{
		{Scale: 1, Format: emote.FormatPNG, URL: "https://cdn.betterttv.net/emote/54fa8f1401e468494b85b537/1x"},
		{Scale: 2, Format: emote.FormatPNG, URL: "https://cdn.betterttv.net/emote/54fa8f1401e468494b85b537/2x"},
		{Scale: 3, Format: emote.FormatPNG, URL: "https://cdn.betterttv.net/emote/54fa8f1401e468494b85b537/3x"},
	}
	if tf.ID != "54fa8f1401e468494b85b537" || tf.Provider != emote.BTTV || tf.Animated || tf.ZeroWidth || len(tf.Images) != 3 {
		t.Fatalf(":tf: = %+v", tf)
	}
	for i := range want {
		if tf.Images[i] != want[i] {
			t.Fatalf("image %d = %+v, want %+v", i, tf.Images[i], want[i])
		}
	}
	byCode := map[string]emote.Emote{}
	for _, e := range got {
		byCode[e.Code] = e
	}
	if sp := byCode["SourPls"]; !sp.Animated || sp.Images[0].Format != emote.FormatGIF || !sp.Images[0].Animated {
		t.Fatalf("SourPls = %+v", sp)
	}
	if a := byCode["AngelThump"]; a.Images[0].Width != 84 || a.Images[0].Height != 28 || a.Images[1].Width != 0 {
		t.Fatalf("AngelThump dims = %+v", a.Images)
	}
	if !byCode["cvHazmat"].ZeroWidth || !byCode["cvMask"].ZeroWidth {
		t.Fatal("cvHazmat/cvMask should be zero-width")
	}
	if byCode["w!"].ZeroWidth {
		t.Fatal("modifier w! must not be zero-width")
	}
}

func TestChannel(t *testing.T) {
	p := newProvider(t, map[string]route{
		"/3/cached/users/twitch/22484632": {200, fixture(t, "channel_22484632.json")},
		"/3/cached/users/twitch/717013":   {200, fixture(t, "channel_717013.json")},
		"/3/cached/users/twitch/1":        {404, fixture(t, "channel_missing.json")},
	}, nil)

	got, err := p.Channel(context.Background(), twitch("22484632"))
	if err != nil {
		t.Fatal(err)
	}
	// 48 channel emotes followed by 227 shared emotes.
	if len(got) != 275 || got[0].Code != "forsenBlunder" || got[47].Code != "forsenTwig" ||
		got[48].Code != "RebeccaBlack" || got[274].Code != "forsenOcarina" {
		t.Fatalf("len=%d first=%q", len(got), got[0].Code)
	}
	if y := got[7]; y.Code != "YESIDOTHINKSOr" || !y.Animated || y.Images[2].URL != "https://cdn.betterttv.net/emote/6027ea208fbb823604bde323/3x" || y.Images[2].Format != emote.FormatGIF {
		t.Fatalf("YESIDOTHINKSOr = %+v", y)
	}

	got, err = p.Channel(context.Background(), twitch("717013"))
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("adiq: got %v, err %v; want empty non-nil", got, err)
	}

	if _, err := p.Channel(context.Background(), twitch("1")); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("missing: err = %v", err)
	}
}

func TestInvalidIDNoRequest(t *testing.T) {
	var calls atomic.Int32
	p := newProvider(t, nil, &calls)
	for _, id := range []string{"", "abc", "1/../../x", "12 3"} {
		if _, err := p.Channel(context.Background(), twitch(id)); !errors.Is(err, provider.ErrNotFound) {
			t.Fatalf("%q: err = %v", id, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("made %d upstream calls", calls.Load())
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"malformed json", 200, `[{"id":`},
		{"wrong shape", 200, `"hello"`},
		{"500", 500, `{"message":"boom"}`},
		{"502 twice", 502, `bad gateway`},
		{"429", 429, `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newProvider(t, map[string]route{
				"/3/cached/emotes/global":     {tt.status, []byte(tt.body)},
				"/3/cached/users/twitch/1234": {tt.status, []byte(tt.body)},
			}, nil)
			if _, err := p.Global(context.Background()); err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("global err = %v", err)
			}
			if _, err := p.Channel(context.Background(), twitch("1234")); err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("channel err = %v", err)
			}
		})
	}
}

func TestContextCancel(t *testing.T) {
	p := newProvider(t, map[string]route{"/3/cached/emotes/global": {200, fixture(t, "global.json")}}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Global(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
