package ffz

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
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "upstream", "ffz", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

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
	return New(upstream.New(upstream.WithRetryBackoff(time.Millisecond)), WithBaseURL(srv.URL+"/v1"))
}

func twitch(id string) emote.ChannelRef {
	return emote.ChannelRef{Platform: emote.PlatformTwitch, ID: id}
}

func TestGlobalOnlyDefaultSets(t *testing.T) {
	p := newProvider(t, map[string]route{"/v1/set/global": {200, fixture(t, "global.json")}}, nil)
	got, err := p.Global(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// default_sets = [3, 1539687]: 11 + 4 emotes; set 1532818 (per-user
	// "Subwoofer Emote Effects") must be excluded.
	if len(got) != 15 || got[0].Code != "ZrehplaR" || got[10].Code != "BibleThump" ||
		got[11].Code != "ffzW" || got[14].Code != "ffzCursed" {
		t.Fatalf("len=%d first=%q last=%q", len(got), got[0].Code, got[len(got)-1].Code)
	}
	for _, e := range got {
		if e.Code == "ffzHyper" {
			t.Fatal("non-default set leaked into global")
		}
		if e.ZeroWidth {
			t.Fatalf("%s: hidden effect modifiers are not overlays", e.Code)
		}
	}
	z := got[0]
	want := []emote.Image{
		{Scale: 1, Format: emote.FormatPNG, URL: "https://cdn.frankerfacez.com/emote/9/1", Width: 33, Height: 30},
		{Scale: 2, Format: emote.FormatPNG, URL: "https://cdn.frankerfacez.com/emote/9/2", Width: 66, Height: 60},
		{Scale: 4, Format: emote.FormatPNG, URL: "https://cdn.frankerfacez.com/emote/9/4", Width: 132, Height: 120},
	}
	if z.ID != "9" || z.Provider != emote.FFZ || z.Animated || len(z.Images) != 3 {
		t.Fatalf("ZrehplaR = %+v", z)
	}
	for i := range want {
		if z.Images[i] != want[i] {
			t.Fatalf("image %d = %+v, want %+v", i, z.Images[i], want[i])
		}
	}
}

func TestChannel(t *testing.T) {
	p := newProvider(t, map[string]route{
		"/v1/room/id/71092938": {200, fixture(t, "room_71092938.json")},
		"/v1/room/id/717013":   {404, fixture(t, "room_717013.json")},
		"/v1/room/id/1":        {404, fixture(t, "room_missing.json")},
	}, nil)
	got, err := p.Channel(context.Background(), twitch("71092938"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Code != "WideHard" || got[0].ID != "246878" ||
		got[0].Images[0].Width != 50 || got[0].Images[2].URL != "https://cdn.frankerfacez.com/emote/246878/4" || got[0].Images[2].Scale != 4 {
		t.Fatalf("got %+v", got)
	}
	for _, id := range []string{"717013", "1"} {
		if _, err := p.Channel(context.Background(), twitch(id)); !errors.Is(err, provider.ErrNotFound) {
			t.Fatalf("%s: err = %v", id, err)
		}
	}
}

func TestAnimatedAndModifier(t *testing.T) {
	body := `{"room":{"set":5},"sets":{
	  "4":{"id":4,"emoticons":[{"id":1,"name":"wrongSet","urls":{"1":"x"}}]},
	  "5":{"id":5,"emoticons":[
	    {"id":739826,"name":"fallDamage","width":32,"height":32,"modifier":false,"modifier_flags":0,
	     "urls":{"4":"https://cdn.frankerfacez.com/emote/739826/4","1":"https://cdn.frankerfacez.com/emote/739826/1","2":"//cdn.frankerfacez.com/emote/739826/2","x":"bad"},
	     "animated":{"2":"https://cdn.frankerfacez.com/emote/739826/animated/2","1":"https://cdn.frankerfacez.com/emote/739826/animated/1","4":"https://cdn.frankerfacez.com/emote/739826/animated/4"}},
	    {"id":2,"name":"overlay","modifier":true,"modifier_flags":0,"urls":{"1":"o"}},
	    {"id":3,"name":"effect","modifier":true,"modifier_flags":3,"urls":{"1":"e"}},
	    {"id":0,"name":"noid"}]}}}`
	p := newProvider(t, map[string]route{"/v1/room/id/42": {200, []byte(body)}}, nil)
	got, err := p.Channel(context.Background(), twitch("42"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d emotes: %+v", len(got), got)
	}
	fd := got[0]
	if !fd.Animated || len(fd.Images) != 6 {
		t.Fatalf("fallDamage = %+v", fd)
	}
	wantOrder := []struct {
		scale int
		f     emote.Format
		anim  bool
	}{{1, emote.FormatWEBP, true}, {1, emote.FormatPNG, false}, {2, emote.FormatWEBP, true}, {2, emote.FormatPNG, false}, {4, emote.FormatWEBP, true}, {4, emote.FormatPNG, false}}
	for i, w := range wantOrder {
		im := fd.Images[i]
		if im.Scale != w.scale || im.Format != w.f || im.Animated != w.anim {
			t.Fatalf("image %d = %+v", i, im)
		}
	}
	if fd.Images[3].URL != "https://cdn.frankerfacez.com/emote/739826/2" {
		t.Fatalf("protocol-relative URL not fixed: %q", fd.Images[3].URL)
	}
	if !got[1].ZeroWidth || got[2].ZeroWidth {
		t.Fatalf("zero width: overlay=%v effect=%v", got[1].ZeroWidth, got[2].ZeroWidth)
	}
}

func TestInvalidIDNoRequest(t *testing.T) {
	var calls atomic.Int32
	p := newProvider(t, nil, &calls)
	for _, id := range []string{"", "xqc", "../set/global"} {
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
		{"malformed json", 200, `{"room":`},
		{"wrong shape", 200, `{"default_sets":"x","room":7}`},
		{"500", 500, `{}`},
		{"503 twice", 503, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newProvider(t, map[string]route{
				"/v1/set/global":   {tt.status, []byte(tt.body)},
				"/v1/room/id/1234": {tt.status, []byte(tt.body)},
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
	p := newProvider(t, map[string]route{"/v1/set/global": {200, fixture(t, "global.json")}}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Global(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
