package v2_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/klauspost/compress/zstd"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apitest"
	v2 "github.com/adiq/temotes/internal/httpapi/v2"
	"github.com/adiq/temotes/internal/service"
)

type list struct {
	Channel *struct {
		ID, Login, Platform string
		DisplayName         string `json:"display_name"`
	} `json:"channel"`
	Providers []struct {
		Name, Status string
		Count        int
	} `json:"providers"`
	Emotes []emote.Emote `json:"emotes"`
}

func decodeList(t *testing.T, b []byte) list {
	t.Helper()
	var l list
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&l); err != nil {
		t.Fatalf("decode: %v\n%.300s", err, b)
	}
	return l
}

func statusLine(l list) string {
	var parts []string
	for _, p := range l.Providers {
		parts = append(parts, p.Name+"="+p.Status)
	}
	return strings.Join(parts, " ")
}

func mustGet(t *testing.T, e *apitest.Env, path string, status int) *httpResult {
	t.Helper()
	w := e.Get(t, path)
	if w.Code != status {
		t.Fatalf("GET %s: %d; want %d\n%s", path, w.Code, status, w.Body.String()[:min(300, w.Body.Len())])
	}
	return &httpResult{w.Header(), w.Body.Bytes()}
}

type httpResult struct {
	h    http.Header
	body []byte
}

func TestProviders(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	r := mustGet(t, e, "/v2/providers", 200)
	if string(r.body) != `{"providers":[{"name":"twitch"},{"name":"7tv"},{"name":"bttv"},{"name":"ffz"},{"name":"kick","experimental":true}]}` {
		t.Fatalf("%s", r.body)
	}
}

func TestLists(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	r := mustGet(t, e, "/v2/global/emotes/all", 200)
	l := decodeList(t, r.body)
	if l.Channel != nil || bytes.Contains(r.body, []byte(`"channel"`)) {
		t.Fatal("global list must not carry a channel")
	}
	if got := statusLine(l); got != "twitch=ok 7tv=ok bttv=ok ffz=ok" {
		t.Fatalf("statuses %s", got)
	}
	// Order: providers as requested, upstream order within; counts add up.
	i := 0
	for _, p := range l.Providers {
		for range p.Count {
			if string(l.Emotes[i].Provider) != p.Name {
				t.Fatalf("emote %d from %s, expected %s", i, l.Emotes[i].Provider, p.Name)
			}
			i++
		}
	}
	if i != len(l.Emotes) || len(l.Emotes) == 0 {
		t.Fatalf("counts %d vs %d emotes", i, len(l.Emotes))
	}
	if r.h.Get(v2.DegradedHeader) != "" || r.h.Get("Cache-Control") != "public, max-age=60, stale-while-revalidate=900" {
		t.Fatalf("headers %v", r.h)
	}
	// Theme only on Twitch images; ids are strings.
	for _, em := range l.Emotes {
		for _, im := range em.Images {
			if (im.Theme != "") != (em.Provider == emote.Twitch) {
				t.Fatalf("theme on %s image: %+v", em.Provider, im)
			}
		}
	}

	// Separators and case; same body for the same selection.
	a := mustGet(t, e, "/v2/global/emotes/7tv,bttv", 200).body
	b := mustGet(t, e, "/v2/global/emotes/7TV.bttv", 200).body
	if !bytes.Equal(a, b) {
		t.Fatal("comma and dot separated lists differ")
	}
	if got := statusLine(decodeList(t, a)); got != "7tv=ok bttv=ok" {
		t.Fatal(got)
	}

	r = mustGet(t, e, "/v2/channels/adiq/emotes/all", 200)
	l = decodeList(t, r.body)
	if l.Channel == nil || l.Channel.ID != "717013" || l.Channel.Login != "adiq" || l.Channel.Platform != "twitch" {
		t.Fatalf("channel %+v", l.Channel)
	}
	if got := statusLine(l); got != "twitch=ok 7tv=ok bttv=ok ffz=not_found" {
		t.Fatalf("statuses %s", got)
	}
	if len(l.Emotes) != 14 || l.Emotes[0].Code != "Bedge" || l.Emotes[0].ID != "01F6MXJD8R000F76KNAAV5HDGD" {
		t.Fatalf("emotes %d %+v", len(l.Emotes), l.Emotes[0])
	}
	if r.h.Get("Cache-Control") != "public, max-age=60, stale-while-revalidate=300" {
		t.Fatalf("Cache-Control %q", r.h.Get("Cache-Control"))
	}
	// Numeric ids are always resolved.
	if !bytes.Equal(mustGet(t, e, "/v2/channels/717013/emotes/all", 200).body, r.body) {
		t.Fatal("id and login differ")
	}
	r = mustGet(t, e, "/v2/channels/twitchdev/emotes/twitch", 200)
	if l := decodeList(t, r.body); len(l.Emotes) == 0 || l.Emotes[0].Provider != emote.Twitch {
		t.Fatalf("twitch channel emotes: %s", r.body)
	}
}

func problem(t *testing.T, e *apitest.Env, path string, status int) map[string]any {
	t.Helper()
	w := e.Get(t, path)
	if w.Code != status {
		t.Fatalf("GET %s: %d; want %d\n%s", path, w.Code, status, w.Body.String()[:min(300, w.Body.Len())])
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("GET %s: Content-Type %q", path, ct)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if int(m["status"].(float64)) != status {
		t.Fatalf("problem status %v", m["status"])
	}
	if status != 404 || !strings.HasPrefix(path, "/v2/channels/") {
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s: error Cache-Control %q", path, cc)
		}
	}
	return m
}

func TestErrors(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	for _, p := range []string{
		"/v2/global/emotes/7tv,7tv", "/v2/global/emotes/7tv.7TV", "/v2/global/emotes/youtube",
		"/v2/global/emotes/all,7tv", "/v2/global/emotes/all-experimental,kick", "/v2/global/emotes/7tv.all-experimental",
		"/v2/global/emotes/kick,KICK", "/v2/global/emotes/all-Experimental,7tv", "/v2/global/emotes/7tv,", "/v2/global/emotes/,7tv", "/v2/global/emotes/7tv,,bttv",
	} {
		m := problem(t, e, p, 400)
		if !strings.Contains(m["detail"].(string), "providers") {
			t.Errorf("%s: %v", p, m)
		}
	}
	for _, p := range []string{
		"/v2/global/emotes/all?formats=bmp", "/v2/global/emotes/all?scales=5", "/v2/global/emotes/all?theme=blue",
		"/v2/global/emotes/all?animated=maybe", "/v2/global/emotes/all/Kappa/image?scale=9",
	} {
		problem(t, e, p, 422)
	}
	w := e.Get(t, "/v2/channels/nosuchuser/emotes/all")
	if w.Code != 404 || w.Header().Get("Cache-Control") != "public, max-age=60" {
		t.Fatalf("unknown channel: %d %q %s", w.Code, w.Header().Get("Cache-Control"), w.Body)
	}
	problem(t, e, "/v2/channels/twitch/nosuchuser", 404)
	for _, p := range []string{
		"/v2/global/emotes/all?formats=all,webp", "/v2/global/emotes/all?formats=webp,webp", "/v2/global/emotes/all?formats=webp,WEBP",
		"/v2/global/emotes/all?theme=none",
	} {
		problem(t, e, p, 422)
	}
	problem(t, e, "/v2/channels/999999999/emotes/7tv", 404) // numeric ids are resolved too
	problem(t, e, "/v2/nope", 404)
	w = e.Do(t, http.MethodPost, "/v2/providers", nil)
	if w.Code != 405 || w.Header().Get("Allow") == "" || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("POST: %d %v", w.Code, w.Header())
	}
	e.Upstream.SetFailing(emote.Twitch, true)
	problem(t, e, "/v2/channels/someone/emotes/all", 503)
}

func TestChannel(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	r := mustGet(t, e, "/v2/channels/twitch/ADIQ", 200)
	want := `{"id":"717013","login":"adiq","display_name":"adiq","avatar":"https://static-cdn.jtvnw.net/jtv_user_pictures/adiq-profile_image-9ffbecb81fdacbd8-300x300.png","platform":"twitch"}`
	if string(r.body) != want {
		t.Fatalf("%s", r.body)
	}
	if !bytes.Equal(mustGet(t, e, "/v2/channels/twitch/717013", 200).body, r.body) {
		t.Fatal("id and login differ")
	}
	// Unknown platforms are a 404 (not a validation error).
	m := problem(t, e, "/v2/channels/youtube/adiq", 404)
	if m["detail"] != "unknown platform" {
		t.Fatalf("unknown platform: %v", m)
	}
	problem(t, e, "/v2/channels/Twitch/adiq", 404) // platforms are lower case
	// The old one-segment route is gone: the standard v2 404.
	for _, p := range []string{"/v2/channels/adiq", "/v2/channels/twitch/adiq/extra"} {
		if m := problem(t, e, p, 404); m["detail"] != "no such route" {
			t.Fatalf("%s: %v", p, m)
		}
	}
	// The list and image routes under /v2/channels/{channel}/ are unchanged.
	mustGet(t, e, "/v2/channels/adiq/emotes/7tv", 200)
	if m := problem(t, e, "/v2/channels/twitch/emotes/7tv", 404); m["detail"] != "channel not found" {
		t.Fatalf("channel named twitch: %v", m)
	}
}

// domain returns the normalised global emotes of every provider, keyed by
// provider and id.
func domain(t *testing.T, e *apitest.Env) map[string]emote.Emote {
	t.Helper()
	res, err := e.Service.Emotes(context.Background(), service.GlobalScope(), v2.DefaultProviders)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]emote.Emote{}
	for i := 0; i < res.Len(); i++ {
		for _, em := range res.At(i).Set.Emotes() {
			out[string(em.Provider)+"/"+em.ID] = em
		}
	}
	return out
}

func hasAnimated(imgs []emote.Image) bool {
	return slices.ContainsFunc(imgs, func(im emote.Image) bool { return im.Animated })
}

func formatsOf(imgs []emote.Image) []emote.Format {
	var out []emote.Format
	for _, im := range imgs {
		if !slices.Contains(out, im.Format) {
			out = append(out, im.Format)
		}
	}
	return out
}

func scalesOf(imgs []emote.Image) []int {
	var out []int
	for _, im := range imgs {
		if !slices.Contains(out, im.Scale) {
			out = append(out, im.Scale)
		}
	}
	return out
}

// filtered fetches a global list with query q and checks its invariants:
// counts add up and every emote has images.
func filtered(t *testing.T, e *apitest.Env, q string) list {
	t.Helper()
	l := decodeList(t, mustGet(t, e, "/v2/global/emotes/all?"+q, 200).body)
	n := 0
	for _, p := range l.Providers {
		n += p.Count
	}
	if n != len(l.Emotes) || n == 0 {
		t.Fatalf("%s: counts %d vs %d emotes", q, n, len(l.Emotes))
	}
	for _, em := range l.Emotes {
		if len(em.Images) == 0 {
			t.Fatalf("%s: emote %s without images", q, em.Code)
		}
	}
	return l
}

func TestDefaultSelection(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	r := mustGet(t, e, "/v2/global/emotes/all", 200)
	// False booleans are omitted; true ones are present.
	for _, f := range []string{`"animated":false`, `"zero_width":false`} {
		if bytes.Contains(r.body, []byte(f)) {
			t.Fatalf("default list contains %s", f)
		}
	}
	for _, f := range []string{`"animated":true`, `"zero_width":true`} {
		if !bytes.Contains(r.body, []byte(f)) {
			t.Fatalf("default list lacks %s", f)
		}
	}
	full := domain(t, e)
	l := filtered(t, e, "")
	if len(l.Emotes) != len(full) {
		t.Fatalf("default list has %d emotes, domain %d", len(l.Emotes), len(full))
	}
	// The provider default format per provider.
	want := map[emote.Provider]func(d emote.Emote) emote.Format{
		emote.SevenTV: func(emote.Emote) emote.Format { return emote.FormatWEBP },
		emote.BTTV:    func(d emote.Emote) emote.Format { return d.Images[0].Format },
		emote.FFZ: func(d emote.Emote) emote.Format {
			if hasAnimated(d.Images) {
				return emote.FormatWEBP
			}
			return emote.FormatPNG
		},
		emote.Twitch: func(d emote.Emote) emote.Format {
			if hasAnimated(d.Images) {
				return emote.FormatGIF
			}
			return emote.FormatPNG
		},
	}
	seen := map[string]bool{}
	for _, em := range l.Emotes {
		d := full[string(em.Provider)+"/"+em.ID]
		if em.Animated != d.Animated || em.ZeroWidth != d.ZeroWidth {
			t.Fatalf("%s: flags changed", em.Code)
		}
		if em.Provider == emote.BTTV && len(formatsOf(d.Images)) != 1 {
			t.Fatalf("BTTV emote %s has several formats", em.Code)
		}
		if !slices.Equal(scalesOf(em.Images), scalesOf(d.Images)) {
			t.Fatalf("%s: scales %v, domain %v", em.Code, scalesOf(em.Images), scalesOf(d.Images))
		}
		anim := hasAnimated(d.Images)
		for i, im := range em.Images {
			if i > 0 && im.Scale <= em.Images[i-1].Scale {
				t.Fatalf("%s: more than one image per scale: %+v", em.Code, em.Images)
			}
			if im.Format != want[em.Provider](d) || im.Animated != anim {
				t.Fatalf("%s %s: image %+v", em.Provider, em.Code, im)
			}
			if (im.Theme != "") != (em.Provider == emote.Twitch) || (im.Theme != "" && im.Theme != emote.ThemeDark) {
				t.Fatalf("%s: theme of %+v", em.Code, im)
			}
		}
		seen[string(em.Provider)+"/"+string(em.Images[0].Format)] = true
	}
	for _, k := range []string{"7tv/webp", "bttv/png", "bttv/gif", "ffz/png", "twitch/png", "twitch/gif"} {
		if !seen[k] {
			t.Errorf("fixtures never exercised %s", k)
		}
	}
}

func TestFormatPreference(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	full := domain(t, e)
	// expect is the selection oracle for a preference list.
	expect := func(d emote.Emote, prefs []emote.Format) (emote.Format, bool) {
		anim := hasAnimated(d.Images)
		f := emote.Format("")
		for _, p := range prefs {
			if slices.ContainsFunc(d.Images, func(im emote.Image) bool { return im.Format == p }) {
				f = p
				break
			}
		}
		if f == "" {
			for _, im := range d.Images {
				if im.Animated == anim {
					f = im.Format
					break
				}
			}
		}
		if !slices.ContainsFunc(d.Images, func(im emote.Image) bool { return im.Format == f && im.Animated == anim }) {
			anim = !anim
		}
		return f, anim
	}
	for _, tc := range []struct {
		q     string
		prefs []emote.Format
		saw   []string // provider/format pairs the fixtures must exercise
	}{
		// 7TV has avif, BetterTTV has neither: provider default.
		{"formats=avif,webp", []emote.Format{emote.FormatAVIF, emote.FormatWEBP}, []string{"7tv/avif", "bttv/png", "bttv/gif", "ffz/png", "twitch/png"}},
		{"formats=webp,avif", []emote.Format{emote.FormatWEBP, emote.FormatAVIF}, []string{"7tv/webp"}},
		// gif for animated 7TV emotes, png for static ones.
		{"formats=gif,png", []emote.Format{emote.FormatGIF, emote.FormatPNG}, []string{"7tv/gif", "7tv/png", "bttv/gif", "bttv/png", "twitch/gif"}},
		// The format wins over the animation: static png of animated Twitch emotes.
		{"formats=png", []emote.Format{emote.FormatPNG}, []string{"7tv/png", "twitch/png"}},
	} {
		l := filtered(t, e, tc.q)
		if len(l.Emotes) != len(full) {
			t.Fatalf("%s: %d emotes, domain %d", tc.q, len(l.Emotes), len(full))
		}
		seen := map[string]bool{}
		for _, em := range l.Emotes {
			d := full[string(em.Provider)+"/"+em.ID]
			f, anim := expect(d, tc.prefs)
			for _, im := range em.Images {
				if im.Format != f || im.Animated != anim {
					t.Fatalf("%s: %s %s image %+v; want %s animated=%v", tc.q, em.Provider, em.Code, im, f, anim)
				}
			}
			seen[string(em.Provider)+"/"+string(f)] = true
		}
		for _, k := range tc.saw {
			if !seen[k] {
				t.Errorf("%s: fixtures never exercised %s", tc.q, k)
			}
		}
	}
	tw := filtered(t, e, "formats=png")
	for _, em := range tw.Emotes {
		if em.Code == "SipTime" && (!em.Animated || em.Images[0].Animated || em.Images[0].Format != emote.FormatPNG) {
			t.Fatalf("formats=png on animated Twitch emote: %+v", em)
		}
	}
	// The order of formats matters.
	a := mustGet(t, e, "/v2/global/emotes/7tv?formats=avif,webp", 200)
	b := mustGet(t, e, "/v2/global/emotes/7tv?formats=webp,avif", 200)
	if bytes.Equal(a.body, b.body) || a.h.Get("Etag") == b.h.Get("Etag") {
		t.Fatal("formats=avif,webp and webp,avif must differ")
	}
}

func TestFormatsAll(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	full := domain(t, e)
	// formats=all&theme=all: every image, as normalised.
	l := filtered(t, e, "formats=all&theme=all")
	if len(l.Emotes) != len(full) {
		t.Fatalf("%d emotes, domain %d", len(l.Emotes), len(full))
	}
	for _, em := range l.Emotes {
		d := full[string(em.Provider)+"/"+em.ID]
		if !reflect.DeepEqual(em, d) {
			t.Fatalf("formats=all&theme=all:\n got %+v\nwant %+v", em, d)
		}
	}
	// formats=all keeps the default dark theme.
	for _, em := range filtered(t, e, "formats=all").Emotes {
		d := full[string(em.Provider)+"/"+em.ID]
		var want []emote.Image
		for _, im := range d.Images {
			if im.Theme != emote.ThemeLight {
				want = append(want, im)
			}
		}
		if !slices.Equal(em.Images, want) {
			t.Fatalf("formats=all %s:\n got %+v\nwant %+v", em.Code, em.Images, want)
		}
	}
	// animated=true: emotes with animated renditions keep only those.
	sawAnimated := false
	pref := filtered(t, e, "formats=all&animated=true")
	for _, em := range pref.Emotes {
		d := full[string(em.Provider)+"/"+em.ID]
		anim := hasAnimated(d.Images)
		for _, im := range em.Images {
			if im.Animated != anim {
				t.Fatalf("formats=all&animated=true %s: %+v", em.Code, im)
			}
		}
		sawAnimated = sawAnimated || anim
		if anim && len(formatsOf(em.Images)) < 2 && em.Provider == emote.SevenTV {
			t.Fatalf("formats=all must keep every animated format of %s", em.Code)
		}
	}
	if !sawAnimated || len(pref.Emotes) != len(full) {
		t.Fatalf("formats=all&animated=true must keep every emote (%d vs %d)", len(pref.Emotes), len(full))
	}
	for _, em := range filtered(t, e, "formats=all&animated=false").Emotes {
		if hasAnimated(em.Images) {
			t.Fatalf("formats=all&animated=false: %s", em.Code)
		}
	}
}

func TestFilters(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	all := filtered(t, e, "")

	check := func(q string, ok func(emote.Emote, emote.Image) bool) list {
		t.Helper()
		l := filtered(t, e, q)
		for _, em := range l.Emotes {
			if len(formatsOf(em.Images)) != 1 {
				t.Fatalf("%s: %s has several formats", q, em.Code)
			}
			for _, im := range em.Images {
				if !ok(em, im) {
					t.Fatalf("%s: image %+v of %s", q, im, em.Code)
				}
			}
		}
		return l
	}
	check("theme=light", func(em emote.Emote, im emote.Image) bool {
		return (em.Provider == emote.Twitch) == (im.Theme == emote.ThemeLight)
	})
	both := check("theme=all", func(em emote.Emote, im emote.Image) bool { return (em.Provider == emote.Twitch) == (im.Theme != "") })
	for _, em := range both.Emotes {
		if em.Provider == emote.Twitch && len(em.Images) != 2*len(scalesOf(em.Images)) {
			t.Fatalf("theme=all: %s %+v", em.Code, em.Images)
		}
	}
	check("scales=1,2", func(_ emote.Emote, im emote.Image) bool { return im.Scale <= 2 })
	static := check("animated=false", func(_ emote.Emote, im emote.Image) bool { return !im.Animated })
	sawAnimatedEmote := false
	for _, em := range static.Emotes {
		sawAnimatedEmote = sawAnimatedEmote || em.Animated // the flag describes the emote
	}
	if !sawAnimatedEmote {
		t.Fatal("animated=false: no animated emote with a static rendition")
	}
	combo := check("formats=webp&scales=4&animated=false&theme=light", func(em emote.Emote, im emote.Image) bool {
		return im.Scale == 4 && !im.Animated && (em.Provider != emote.SevenTV || im.Format == emote.FormatWEBP)
	})
	if len(combo.Emotes) >= len(all.Emotes) {
		t.Fatal("combined filters filtered nothing")
	}

	// Canonicalisation: explicit defaults are the default view (same body,
	// same cache entry), and the order of scales does not matter.
	def := mustGet(t, e, "/v2/global/emotes/all", 200)
	n := e.Responses.Len()
	for _, q := range []string{"animated=true", "theme=dark", "scales=4,3,2,1", "animated=true&theme=dark&scales=1,2,3,4"} {
		r := mustGet(t, e, "/v2/global/emotes/all?"+q, 200)
		if !bytes.Equal(r.body, def.body) || r.h.Get("Etag") != def.h.Get("Etag") {
			t.Fatalf("%s differs from the default view", q)
		}
	}
	if e.Responses.Len() != n {
		t.Fatal("explicit defaults must share the default view's cache entry")
	}
	a := mustGet(t, e, "/v2/global/emotes/all?formats=png,webp&scales=2,1", 200)
	b := mustGet(t, e, "/v2/global/emotes/all?scales=1,2&formats=png,webp", 200)
	if !bytes.Equal(a.body, b.body) || a.h.Get("Etag") != b.h.Get("Etag") {
		t.Fatal("equivalent filters produced different responses")
	}
	// With formats=all, animated=true is not the default.
	x := mustGet(t, e, "/v2/global/emotes/all?formats=all", 200)
	y := mustGet(t, e, "/v2/global/emotes/all?formats=all&animated=true", 200)
	if bytes.Equal(x.body, y.body) {
		t.Fatal("formats=all: animated=true filtered nothing")
	}
}

func TestImage(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	loc := func(path string, status int) string {
		t.Helper()
		w := e.Get(t, path)
		if w.Code != status {
			t.Fatalf("GET %s: %d; want %d\n%s", path, w.Code, status, w.Body.String()[:min(300, w.Body.Len())])
		}
		if status == 307 && w.Header().Get("Cache-Control") != "public, max-age=86400" {
			t.Fatalf("GET %s: Cache-Control %q", path, w.Header().Get("Cache-Control"))
		}
		return w.Header().Get("Location")
	}
	// Bedge (7TV, static): largest webp by default.
	if got := loc("/v2/channels/adiq/emotes/all/Bedge/image", 307); got != "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/4x.webp" {
		t.Fatal(got)
	}
	if got := loc("/v2/channels/adiq/emotes/7tv/Bedge/image?scale=2&format=png", 307); got != "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/2x.png" {
		t.Fatal(got)
	}
	// Codes are URL-decoded and case-sensitive.
	if got := loc("/v2/global/emotes/bttv/"+url.PathEscape(":tf:")+"/image", 307); got != "https://cdn.betterttv.net/emote/54fa8f1401e468494b85b537/3x" {
		t.Fatal(got)
	}
	problem(t, e, "/v2/channels/adiq/emotes/all/bedge/image", 404)
	problem(t, e, "/v2/channels/adiq/emotes/7tv/Bedge/image?format=gif", 404) // no such rendition
	problem(t, e, "/v2/channels/nosuchuser/emotes/all/Bedge/image", 404)

	// Animated emote: animated by default, static on request.
	l := decodeList(t, mustGet(t, e, "/v2/global/emotes/7tv?animated=true", 200).body)
	var animated *emote.Emote
	for i := range l.Emotes {
		if l.Emotes[i].Animated && l.Emotes[i].Images[0].Animated {
			animated = &l.Emotes[i]
			break
		}
	}
	if animated == nil {
		t.Fatal("no animated 7TV global emote in fixtures")
	}
	base := "/v2/global/emotes/7tv/" + url.PathEscape(animated.Code) + "/image"
	if got := loc(base, 307); !strings.Contains(got, "4x.webp") {
		t.Fatalf("animated default: %s", got)
	}
	static := loc(base+"?animated=false", 307)
	if static == loc(base, 307) {
		t.Fatalf("animated=false returned the animated rendition %s", static)
	}
	// Twitch theme preference (default dark).
	tw := decodeList(t, mustGet(t, e, "/v2/global/emotes/twitch", 200).body).Emotes[0]
	tbase := "/v2/global/emotes/twitch/" + url.PathEscape(tw.Code) + "/image"
	if got := loc(tbase, 307); !strings.Contains(got, "/dark/3.0") {
		t.Fatalf("twitch default: %s", got)
	}
	if got := loc(tbase+"?theme=light&scale=1", 307); !strings.Contains(got, "/light/1.0") {
		t.Fatalf("twitch light: %s", got)
	}
	// Animated Twitch emote: gif (the provider default for animated
	// renditions) by default; the static png on request or with format=png.
	sip := "/v2/global/emotes/twitch/SipTime/image"
	if got := loc(sip, 307); !strings.Contains(got, "/animated/dark/3.0") {
		t.Fatalf("animated twitch default: %s", got)
	}
	for _, q := range []string{"?animated=false", "?format=png"} {
		if got := loc(sip+q, 307); !strings.Contains(got, "/static/dark/3.0") {
			t.Fatalf("animated twitch %s: %s", q, got)
		}
	}
	problem(t, e, sip+"?format=gif&animated=false", 404)
}

func TestStatusMapping(t *testing.T) {
	clk := apitest.NewFakeClock()
	e := apitest.New(t, apitest.Options{Clock: clk})
	path := "/v2/global/emotes/7tv,bttv"
	first := mustGet(t, e, path, 200)

	e.Upstream.SetFailing(emote.SevenTV, true)
	// Within the soft TTL: still ok from cache.
	if r := mustGet(t, e, path, 200); statusLine(decodeList(t, r.body)) != "7tv=ok bttv=ok" {
		t.Fatal("fresh cache must be ok")
	}
	// Past the hard TTL (6 × 900s) the reload fails: stale data, degraded.
	clk.Advance(6*900*time.Second + time.Second)
	r := mustGet(t, e, path, 200)
	l := decodeList(t, r.body)
	if got := statusLine(l); got != "7tv=degraded bttv=ok" {
		t.Fatalf("statuses %s", got)
	}
	if l.Providers[0].Count == 0 || r.h.Get(v2.DegradedHeader) != "true" || r.h.Get("Cache-Control") != "public, max-age=5" {
		t.Fatalf("degraded: count %d headers %v", l.Providers[0].Count, r.h)
	}
	if r.h.Get("Etag") == first.h.Get("Etag") {
		t.Fatal("a degraded body must not share the ETag of the ok body")
	}
	// A channel 7TV has never served: unavailable.
	r = mustGet(t, e, "/v2/channels/adiq/emotes/7tv,ffz", 200)
	if got := statusLine(decodeList(t, r.body)); got != "7tv=unavailable ffz=not_found" || r.h.Get(v2.DegradedHeader) != "true" {
		t.Fatalf("unavailable: %s", got)
	}
	// Recovery.
	e.Upstream.SetFailing(emote.SevenTV, false)
	r = mustGet(t, e, "/v2/channels/adiq/emotes/7tv,ffz", 200)
	if got := statusLine(decodeList(t, r.body)); got != "7tv=ok ffz=not_found" || r.h.Get(v2.DegradedHeader) != "" {
		t.Fatalf("recovered: %s", got)
	}
}

func TestConditionalHeadAndCompression(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	path := "/v2/global/emotes/all"
	r := mustGet(t, e, path, 200)
	etag := r.h.Get("Etag")
	if !strings.HasPrefix(etag, `"`) {
		t.Fatalf("ETag %q", etag)
	}
	w := e.Do(t, http.MethodGet, path, map[string]string{"If-None-Match": etag})
	if w.Code != 304 || w.Body.Len() != 0 {
		t.Fatalf("If-None-Match: %d %d bytes", w.Code, w.Body.Len())
	}
	w = e.Do(t, http.MethodHead, path, nil)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != r.h.Get("Content-Length") {
		t.Fatalf("HEAD: %d %d %q", w.Code, w.Body.Len(), w.Header().Get("Content-Length"))
	}
	for _, enc := range []string{"gzip", "zstd"} {
		w := e.Do(t, http.MethodGet, path, map[string]string{"Accept-Encoding": enc})
		if w.Code != 200 || w.Header().Get("Content-Encoding") != enc || w.Header().Get("Etag") != "W/"+etag {
			t.Fatalf("%s: %d %v", enc, w.Code, w.Header())
		}
		var plain []byte
		switch enc {
		case "gzip":
			zr, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			plain, _ = io.ReadAll(zr)
		case "zstd":
			zr, err := zstd.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			plain, _ = io.ReadAll(zr)
			zr.Close()
		}
		if !bytes.Equal(plain, r.body) {
			t.Fatalf("%s body differs", enc)
		}
		// The weak ETag still validates.
		w2 := e.Do(t, http.MethodGet, path, map[string]string{"Accept-Encoding": enc, "If-None-Match": w.Header().Get("Etag")})
		if w2.Code != 304 {
			t.Fatalf("%s If-None-Match: %d", enc, w2.Code)
		}
	}
	// Same v1 route is precompressed too.
	w = e.Do(t, http.MethodGet, "/v1/global/emotes/all", map[string]string{"Accept-Encoding": "zstd, gzip;q=0.5"})
	if w.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("v1 encoding %q", w.Header().Get("Content-Encoding"))
	}
	n := e.Responses.Len()
	for range 5 {
		mustGet(t, e, path, 200)
	}
	if e.Responses.Len() != n {
		t.Fatal("repeat requests must hit the assembled-response cache")
	}
}

func TestOpenAPIDocument(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	r := mustGet(t, e, "/v2/openapi.json", 200)
	var doc struct {
		OpenAPI    string                    `json:"openapi"`
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(r.body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("openapi %q", doc.OpenAPI)
	}
	for _, p := range []string{
		"/v2/providers", "/v2/global/emotes/{providers}", "/v2/channels/{channel}/emotes/{providers}",
		"/v2/channels/{platform}/{channel}", "/v2/global/emotes/{providers}/{code}/image",
		"/v2/channels/{channel}/emotes/{providers}/{code}/image",
		"/v2/channels/{platform}/{channel}/emotes/{providers}",
		"/v2/channels/{platform}/{channel}/emotes/{providers}/{code}/image",
	} {
		if doc.Paths[p]["get"] == nil {
			t.Errorf("document lacks GET %s", p)
		}
	}
	for _, s := range []string{"EmoteList", "Emote", "Image", "Channel", "ProviderStatus", "ProviderList", "ErrorModel"} {
		if doc.Components.Schemas[s] == nil {
			t.Errorf("document lacks schema %s", s)
		}
	}
	y := mustGet(t, e, "/v2/openapi.yaml", 200)
	if !bytes.Contains(y.body, []byte("openapi: 3.1.0")) {
		t.Fatalf("yaml: %.200s", y.body)
	}

	// Real responses validate against the documented schemas.
	oapi, err := v2.OpenAPI(v2.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	reg := oapi.Components.Schemas
	for path, schema := range map[string]string{
		"/v2/global/emotes/all":                         "EmoteList",
		"/v2/global/emotes/all?formats=all&theme=all":   "EmoteList",
		"/v2/channels/adiq/emotes/all":                  "EmoteList",
		"/v2/channels/twitchdev/emotes/all?scales=1,4":  "EmoteList",
		"/v2/channels/adiq/emotes/all?formats=avif,png": "EmoteList",
		"/v2/channels/twitch/adiq":                      "Channel",
		"/v2/providers":                                 "ProviderList",
	} {
		var v any
		if err := json.Unmarshal(mustGet(t, e, path, 200).body, &v); err != nil {
			t.Fatal(err)
		}
		res := &huma.ValidateResult{}
		huma.Validate(reg, reg.Map()[schema], huma.NewPathBuffer([]byte{}, 0), huma.ModeReadFromServer, v, res)
		if len(res.Errors) > 0 {
			t.Errorf("%s does not match %s: %v", path, schema, res.Errors[:min(5, len(res.Errors))])
		}
	}
	// False booleans are optional in the schema; {platform} is a documented
	// enum.
	for name, props := range map[string][]string{"Emote": {"animated", "zero_width"}, "Image": {"animated"}} {
		for _, p := range props {
			if slices.Contains(reg.Map()[name].Required, p) {
				t.Errorf("%s.%s is required", name, p)
			}
		}
	}
	for _, path := range []string{
		"/v2/channels/{platform}/{channel}", "/v2/channels/{platform}/{channel}/emotes/{providers}",
		"/v2/channels/{platform}/{channel}/emotes/{providers}/{code}/image",
	} {
		var platform *huma.Param
		for _, p := range oapi.Paths[path].Get.Parameters {
			if p.Name == "platform" {
				platform = p
			}
		}
		if platform == nil || platform.In != "path" || !slices.Equal(platform.Schema.Enum, []any{"twitch", "kick"}) ||
			!strings.Contains(platform.Description, "Experimental") {
			t.Fatalf("%s: platform parameter %+v", path, platform)
		}
	}
}

func TestEncodeMatchesDomainJSON(t *testing.T) {
	es := []emote.Emote{
		{ID: "1", Code: "<3 & >", Provider: emote.Twitch, Animated: true, Images: []emote.Image{
			{Scale: 1, Format: emote.FormatGIF, Animated: true, Theme: emote.ThemeDark, URL: "https://x/1?a=1&b=2"},
		}},
		{ID: "2", Code: "żółć", Provider: emote.SevenTV, ZeroWidth: true, Images: []emote.Image{
			{Scale: 4, Format: emote.FormatAVIF, URL: "u", Width: 128, Height: 112},
		}},
		{ID: "3", Code: "x", Provider: emote.FFZ, Images: []emote.Image{}},
	}
	// The documented types marshalled by encoding/json.
	doc := make([]v2.Emote, len(es))
	for i, e := range es {
		doc[i] = v2.Emote{ID: e.ID, Code: e.Code, Provider: string(e.Provider), Animated: e.Animated, ZeroWidth: e.ZeroWidth, Images: []v2.Image{}}
		for _, im := range e.Images {
			doc[i].Images = append(doc[i].Images, v2.Image{
				Scale: im.Scale, Format: string(im.Format), Animated: im.Animated, Theme: string(im.Theme),
				URL: im.URL, Width: im.Width, Height: im.Height,
			})
		}
	}
	want, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if got := "[" + string(v2.Encode(es)) + "]"; got != string(want) {
		t.Fatalf("\n got: %s\nwant: %s", got, want)
	}
}
