package seventv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "upstream", "seventv", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type gqlReq struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func newProvider(t *testing.T, h func(w http.ResponseWriter, req gqlReq)) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		var req gqlReq
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &req); err != nil {
			w.WriteHeader(400)
			return
		}
		h(w, req)
	}))
	t.Cleanup(srv.Close)
	c := upstream.New(upstream.WithRetryBackoff(time.Millisecond))
	return New(c, WithEndpoint(srv.URL))
}

func serve(body []byte) func(http.ResponseWriter, gqlReq) {
	return func(w http.ResponseWriter, _ gqlReq) { _, _ = w.Write(body) }
}

func TestGlobal(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, req gqlReq) {
		if !strings.Contains(req.Query, "global") {
			w.WriteHeader(400)
			return
		}
		_, _ = w.Write(fixture(t, "v4_global.json"))
	})
	got, err := p.Global(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 45 {
		t.Fatalf("len = %d, want 45", len(got))
	}
	if got[0].Code != "SteerR" || got[len(got)-1].Code != "xdx" {
		t.Fatalf("first/last = %q/%q", got[0].Code, got[len(got)-1].Code)
	}
	e := got[0]
	if e.ID != "01FHPDFPMG000DWASEV07BSCYM" || !e.Animated || !e.ZeroWidth || e.Provider != emote.SevenTV {
		t.Fatalf("SteerR = %+v", e)
	}
	// Images sorted by scale, then webp, avif, gif, png; static before animated.
	first := e.Images[0]
	if first.Scale != 1 || first.Format != emote.FormatWEBP || first.Animated ||
		first.URL != "https://cdn.7tv.app/emote/01FHPDFPMG000DWASEV07BSCYM/1x_static.webp" || first.Width != 32 {
		t.Fatalf("first image = %+v", first)
	}
	if second := e.Images[1]; second.URL != "https://cdn.7tv.app/emote/01FHPDFPMG000DWASEV07BSCYM/1x.webp" || !second.Animated {
		t.Fatalf("second image = %+v", second)
	}
	assertSorted(t, e.Images)
}

func assertSorted(t *testing.T, imgs []emote.Image) {
	t.Helper()
	rank := map[emote.Format]int{emote.FormatWEBP: 0, emote.FormatAVIF: 1, emote.FormatGIF: 2, emote.FormatPNG: 3}
	key := func(i emote.Image) int {
		a := 0
		if i.Animated {
			a = 1
		}
		return i.Scale*100 + rank[i.Format]*10 + a
	}
	for i := 1; i < len(imgs); i++ {
		if key(imgs[i-1]) > key(imgs[i]) {
			t.Fatalf("images not sorted at %d: %+v then %+v", i, imgs[i-1], imgs[i])
		}
	}
}

// Kick channels are looked up by their Kick user id through 7TV's KICK
// connection; Twitch ones through TWITCH; other platforms never reach 7TV.
func TestChannelPlatforms(t *testing.T) {
	var mu sync.Mutex
	var reqs []gqlReq
	p := newProvider(t, func(w http.ResponseWriter, req gqlReq) {
		mu.Lock()
		reqs = append(reqs, req)
		mu.Unlock()
		name := "v4_channel_717013.json"
		if req.Variables["platform"] == "KICK" {
			name = "v4_channel_kick_676.json"
		}
		_, _ = w.Write(fixture(t, name))
	})
	got, err := p.Channel(context.Background(), emote.ChannelRef{Platform: emote.PlatformKick, ID: "676", Login: "xqc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 12 || got[0].Code != "peepoClap" || got[0].Provider != emote.SevenTV {
		t.Fatalf("got %d emotes, first %+v", len(got), got[0])
	}
	if _, err := p.Channel(context.Background(), emote.ChannelRef{Platform: emote.PlatformTwitch, ID: "717013"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Channel(context.Background(), emote.ChannelRef{ID: "717013"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Channel(context.Background(), emote.ChannelRef{Platform: "youtube", ID: "1"}); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("unknown platform: %v", err)
	}
	if _, err := p.Channel(context.Background(), emote.ChannelRef{Platform: emote.PlatformKick, ID: "xqc"}); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("non-numeric kick id: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 3 {
		t.Fatalf("%d requests", len(reqs))
	}
	for i, want := range []map[string]any{
		{"platform": "KICK", "id": "676"},
		{"platform": "TWITCH", "id": "717013"},
		{"platform": "TWITCH", "id": "717013"},
	} {
		if !reflect.DeepEqual(reqs[i].Variables, want) {
			t.Errorf("request %d variables %v, want %v", i, reqs[i].Variables, want)
		}
		if !strings.Contains(reqs[i].Query, "userByConnection(platform:$platform,platformId:$id)") ||
			!strings.Contains(reqs[i].Query, "$platform:Platform!") {
			t.Errorf("request %d query %s", i, reqs[i].Query)
		}
	}
}

func TestChannel(t *testing.T) {
	var gotID atomic.Value
	p := newProvider(t, func(w http.ResponseWriter, req gqlReq) {
		gotID.Store(req.Variables["id"])
		_, _ = w.Write(fixture(t, "v4_channel_717013.json"))
	})
	got, err := p.Channel(context.Background(), emote.ChannelRef{Platform: emote.PlatformTwitch, ID: "717013"})
	if err != nil {
		t.Fatal(err)
	}
	if gotID.Load() != "717013" {
		t.Fatalf("id variable = %v", gotID.Load())
	}
	if len(got) != 14 || got[0].Code != "Bedge" || got[13].Code != "Harambe" {
		t.Fatalf("got %d emotes, first %q", len(got), got[0].Code)
	}
	b := got[0]
	if b.ID != "01F6MXJD8R000F76KNAAV5HDGD" || b.Animated || b.ZeroWidth {
		t.Fatalf("Bedge = %+v", b)
	}
	// webp, avif, png per scale 1-4 (Bedge is static).
	want := "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/1x.webp"
	if b.Images[0].URL != want || b.Images[0].Format != emote.FormatWEBP || b.Images[len(b.Images)-1].Scale != 4 {
		t.Fatalf("Bedge images = %+v", b.Images)
	}
	assertSorted(t, b.Images)
}

func TestChannelNotFound(t *testing.T) {
	tests := []struct {
		name string
		id   string
		body string
	}{
		{"null user", "1", string(fixture(t, "v4_channel_missing.json"))},
		{"null active set", "1", `{"data":{"users":{"userByConnection":{"id":"x","style":{"activeEmoteSetId":null,"activeEmoteSet":null}}}}}`},
		{"non-numeric id", "abc\"){x}", ""},
		{"empty id", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			p := newProvider(t, func(w http.ResponseWriter, _ gqlReq) {
				calls.Add(1)
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := p.Channel(context.Background(), emote.ChannelRef{Platform: emote.PlatformTwitch, ID: tt.id})
			if !errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("err = %v, want ErrNotFound", err)
			}
			if tt.body == "" && calls.Load() != 0 {
				t.Fatal("invalid id must not reach upstream")
			}
		})
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"graphql errors", 200, `{"data":null,"errors":[{"message":"Unknown field"}]}`},
		{"malformed json", 200, `{"data":{"users":`},
		{"wrong shape", 200, `{"data":{"users":[1,2]}}`},
		{"empty data", 200, `{}`},
		{"5xx", 500, `oops`},
		{"503 twice", 503, `busy`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newProvider(t, func(w http.ResponseWriter, _ gqlReq) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := p.Channel(context.Background(), emote.ChannelRef{ID: "717013"})
			if err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("channel err = %v, want real error", err)
			}
			_, err = p.Global(context.Background())
			if err == nil || errors.Is(err, provider.ErrNotFound) {
				t.Fatalf("global err = %v, want real error", err)
			}
		})
	}
}

func TestContextCancel(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, _ gqlReq) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write(fixture(t, "v4_global.json"))
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Global(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// TestPagination simulates 7TV truncating the unpaginated response.
func TestPagination(t *testing.T) {
	mk := func(codes ...string) string {
		var items []string
		for _, c := range codes {
			items = append(items, fmt.Sprintf(`{"id":"i%s","alias":"%s","flags":{"zeroWidth":false},"emote":{"id":"e%s","defaultName":"%s","flags":{"animated":false},"images":[{"url":"u","mime":"image/webp","scale":1,"width":1,"height":1,"frameCount":1}]}}`, c, c, c, c))
		}
		return strings.Join(items, ",")
	}
	var mu sync.Mutex
	var pages []any
	p := newProvider(t, func(w http.ResponseWriter, req gqlReq) {
		mu.Lock()
		pages = append(pages, req.Variables["page"])
		mu.Unlock()
		var items string
		switch req.Variables["page"] {
		case nil:
			items = mk("a", "b")
		case float64(1):
			items = mk("a", "b")
		case float64(2):
			items = mk("b", "c") // overlap must be de-duplicated
		default:
			items = mk("d")
		}
		fmt.Fprintf(w, `{"data":{"emoteSets":{"global":{"id":"g","name":"g","emotes":{"totalCount":4,"pageCount":3,"items":[%s]}}}}}`, items)
	})
	got, err := p.Global(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	var codes []string
	for _, e := range got {
		codes = append(codes, e.Code)
	}
	if strings.Join(codes, ",") != "a,b,c,d" {
		t.Fatalf("codes = %v (pages requested %v)", codes, pages)
	}
	if len(pages) != 4 {
		t.Fatalf("pages requested = %v", pages)
	}
}

func TestMalformedItemsSkipped(t *testing.T) {
	body := `{"data":{"emoteSets":{"global":{"emotes":{"totalCount":3,"items":[
		{"id":"1","alias":"ok","emote":{"id":"e1","flags":{"animated":true},"images":[
			{"url":"x4","mime":"image/gif","scale":4,"frameCount":3},
			{"url":"bad","mime":"image/jxl","scale":1},
			{"url":"bad2","mime":"image/png","scale":9},
			{"url":"x1","mime":"image/png","scale":1,"frameCount":1}]}},
		{"id":"2","alias":"noemote","emote":null},
		{"id":"3","alias":"","emote":{"id":"e3","defaultName":"fallback","images":[]}}]}}}}}`
	p := newProvider(t, serve([]byte(body)))
	got, err := p.Global(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Code != "fallback" {
		t.Fatalf("got %+v", got)
	}
	if len(got[0].Images) != 2 || got[0].Images[0].URL != "x1" || !got[0].Images[1].Animated {
		t.Fatalf("images %+v", got[0].Images)
	}
}
