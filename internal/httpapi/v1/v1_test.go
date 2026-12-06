package v1_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apitest"
	v1 "github.com/adiq/temotes/internal/httpapi/v1"
)

func TestParseServicesPrecedence(t *testing.T) {
	cases := []struct {
		in   string
		want []emote.Provider
		msg  string
	}{
		{"all", []emote.Provider{emote.Twitch, emote.SevenTV, emote.BTTV, emote.FFZ}, ""},
		{"ALL", []emote.Provider{emote.Twitch, emote.SevenTV, emote.BTTV, emote.FFZ}, ""},
		{"ffz.7TV", []emote.Provider{emote.FFZ, emote.SevenTV}, ""},
		{"bttv", []emote.Provider{emote.BTTV}, ""},
		{"7tv.7tv", nil, "Duplicate services specified"},
		{"foo.foo", nil, "Duplicate services specified"},          // duplicates beat invalid names
		{"all.all", nil, "Duplicate services specified"},          // ... and the all check
		{"all.foo", nil, "Cannot specify all and other services"}, // all beats invalid names
		{"foo.all", nil, "Cannot specify all and other services"},
		{"7tv.foo.bar", nil, "Invalid service: foo"}, // first invalid, lower-cased
		{"7tv.FOO", nil, "Invalid service: foo"},
		{"7tv.", nil, "Invalid service: "},
		{"7tv..bttv", nil, "Invalid service: "},
		{"a.b.c.d.e.f.g.h.i.j", nil, "Invalid service: a"},
		{"a.b.c.d.e.f.g.h.i.a", nil, "Duplicate services specified"},
	}
	for _, c := range cases {
		got, n, msg := v1.ParseServices(c.in)
		if msg != c.msg {
			t.Errorf("%q: msg %q; want %q", c.in, msg, c.msg)
			continue
		}
		if msg == "" && strings.Join(provStrings(got[:n]), ",") != strings.Join(provStrings(c.want), ",") {
			t.Errorf("%q: %v; want %v", c.in, got[:n], c.want)
		}
	}
}

func provStrings(ps []emote.Provider) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return out
}

// legacyEmote mirrors the v1 (Fiber) wire types; encoding/json output of
// these is what v1 served.
type legacyURL struct {
	Size string `json:"size"`
	URL  string `json:"url"`
}

type legacyEmote struct {
	Provider int         `json:"provider"`
	Code     string      `json:"code"`
	URLs     []legacyURL `json:"urls"`
}

func TestEncodeMatchesLegacyEncoder(t *testing.T) {
	emotes := []emote.Emote{
		{ID: "555555584", Code: "<3", Provider: emote.Twitch, Images: []emote.Image{
			{Scale: 1, Format: emote.FormatPNG, Theme: emote.ThemeLight, URL: "x"}, {Scale: 1, Format: emote.FormatPNG, Theme: emote.ThemeDark, URL: "x"},
			{Scale: 2, Format: emote.FormatPNG, Theme: emote.ThemeLight, URL: "x"}, {Scale: 4, Format: emote.FormatPNG, Theme: emote.ThemeLight, URL: "x"},
		}},
		{ID: "darkonly", Code: "D:", Provider: emote.Twitch, Images: []emote.Image{{Scale: 1, Theme: emote.ThemeDark}, {Scale: 4, Theme: emote.ThemeDark}}},
		{ID: "01ABC", Code: "a&b>c", Provider: emote.SevenTV},
		{ID: "54fa", Code: `"quoted"\`, Provider: emote.BTTV},
		{ID: "9", Code: "żółć 😀", Provider: emote.FFZ, Images: []emote.Image{
			{Scale: 1, Format: emote.FormatPNG, URL: "https://cdn.frankerfacez.com/emote/9/1"},
			{Scale: 2, Format: emote.FormatWEBP, Animated: true, URL: "https://cdn.frankerfacez.com/emote/9/animated/2"},
			{Scale: 2, Format: emote.FormatPNG, URL: "https://cdn.frankerfacez.com/emote/9/2"},
			{Scale: 4, Format: emote.FormatPNG, URL: "https://cdn.frankerfacez.com/emote/9/4?a=1&b=<2>"},
		}},
	}
	want := []legacyEmote{
		{0, "<3", []legacyURL{
			{"1x", "https://static-cdn.jtvnw.net/emoticons/v2/555555584/default/light/1.0"},
			{"2x", "https://static-cdn.jtvnw.net/emoticons/v2/555555584/default/light/2.0"},
			{"4x", "https://static-cdn.jtvnw.net/emoticons/v2/555555584/default/light/3.0"},
		}},
		{0, "D:", []legacyURL{
			{"1x", "https://static-cdn.jtvnw.net/emoticons/v2/darkonly/default/dark/1.0"},
			{"4x", "https://static-cdn.jtvnw.net/emoticons/v2/darkonly/default/dark/3.0"},
		}},
		{1, "a&b>c", []legacyURL{
			{"1x", "https://cdn.7tv.app/emote/01ABC/1x.webp"}, {"2x", "https://cdn.7tv.app/emote/01ABC/2x.webp"},
			{"3x", "https://cdn.7tv.app/emote/01ABC/3x.webp"}, {"4x", "https://cdn.7tv.app/emote/01ABC/4x.webp"},
		}},
		{2, `"quoted"\`, []legacyURL{
			{"1x", "https://cdn.betterttv.net/emote/54fa/1x"}, {"2x", "https://cdn.betterttv.net/emote/54fa/2x"},
			{"3x", "https://cdn.betterttv.net/emote/54fa/3x"},
		}},
		{3, "żółć 😀", []legacyURL{
			{"1x", "https://cdn.frankerfacez.com/emote/9/1"}, {"2x", "https://cdn.frankerfacez.com/emote/9/2"},
			{"4x", "https://cdn.frankerfacez.com/emote/9/4?a=1&b=<2>"},
		}},
	}
	wb, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got := "[" + string(v1.Encode(emotes)) + "]"
	if got != string(wb) {
		t.Fatalf("v1 encoding differs from encoding/json of the legacy types\n got: %s\nwant: %s", got, wb)
	}
	if strings.Contains(got, "<") || strings.Contains(got, "&") || strings.Contains(got, ">") {
		t.Fatal("HTML characters must be escaped like encoding/json")
	}
	if len(v1.Encode(nil)) != 0 {
		t.Fatal("non-empty fragment for no emotes")
	}
}

func get(t *testing.T, e *apitest.Env, path string) (int, string, http.Header) {
	t.Helper()
	w := e.Get(t, path)
	return w.Code, w.Body.String(), w.Header()
}

func TestProxy(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	// Give adiq's BTTV channel an emote whose code also exists in its 7TV set.
	e.Upstream.Override("bttv/channel_717013.json", []byte(`{"id":"x","channelEmotes":[{"id":"bttvBedge","code":"Bedge","imageType":"png"}],"sharedEmotes":[]}`))
	cases := []struct {
		path, location string
	}{
		{"/v1/channel/adiq/emotes/7tv/proxy?emote=Bedge", "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/4x.webp"},
		{"/v1/channel/adiq/emotes/7tv/proxy?emote=Bedge&size=2x", "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/2x.webp"},
		{"/v1/channel/adiq/emotes/bttv.7tv/proxy?emote=Bedge", "https://cdn.betterttv.net/emote/bttvBedge/3x"},
		{"/v1/channel/adiq/emotes/bttv.7tv/proxy?emote=Bedge&size=1x", "https://cdn.betterttv.net/emote/bttvBedge/1x"},
		// BTTV has no 4x: v1 moves on to the next provider.
		{"/v1/channel/adiq/emotes/bttv.7tv/proxy?emote=Bedge&size=4x", "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/4x.webp"},
		{"/v1/channel/717013/emotes/all/proxy?emote=Bedge", "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/4x.webp"},
	}
	for _, c := range cases {
		code, body, h := get(t, e, c.path)
		if code != http.StatusTemporaryRedirect || h.Get("Location") != c.location || body != "" {
			t.Errorf("%s: %d %q %q; want 307 %q", c.path, code, h.Get("Location"), body, c.location)
		}
		if cc := h.Get("Cache-Control"); cc != "public, max-age=86400" {
			t.Errorf("%s: Cache-Control %q", c.path, cc)
		}
	}
	errs := []struct {
		path   string
		status int
		body   string
	}{
		{"/v1/channel/adiq/emotes/7tv/proxy", 400, `{"error":"emote is required"}`},
		{"/v1/channel/nosuchuser/emotes/foo/proxy", 400, `{"error":"emote is required"}`}, // emote checked first
		{"/v1/channel/nosuchuser/emotes/foo/proxy?emote=x&size=8x", 400, `{"error":"invalid size"}`},
		{"/v1/channel/adiq/emotes/7tv/proxy?emote=Bedge&size=4X", 400, `{"error":"invalid size"}`},
		{"/v1/channel/nosuchuser/emotes/foo/proxy?emote=x", 404, `{"error":"User not found"}`},
		{"/v1/channel/adiq/emotes/foo/proxy?emote=x", 400, `{"error":"Invalid service: foo"}`},
		{"/v1/channel/adiq/emotes/7tv/proxy?emote=bedge", 404, `{"error":"emote not found"}`}, // case-sensitive
		{"/v1/channel/adiq/emotes/bttv/proxy?emote=Bedge&size=4x", 404, `{"error":"emote not found"}`},
	}
	for _, c := range errs {
		code, body, h := get(t, e, c.path)
		if code != c.status || body != c.body {
			t.Errorf("%s: %d %s; want %d %s", c.path, code, body, c.status, c.body)
		}
		if h.Get("Location") != "" {
			t.Errorf("%s: unexpected Location", c.path)
		}
	}
}

func TestNumericChannelIsNotResolved(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	code, body, _ := get(t, e, "/v1/channel/717013/emotes/7tv.bttv.ffz")
	if code != 200 || !strings.HasPrefix(body, `[{"provider":1,"code":"Bedge"`) {
		t.Fatalf("%d %.200s", code, body)
	}
	if n := e.Upstream.Hits(emote.Twitch); n != 0 {
		t.Fatalf("numeric channel caused %d Twitch requests; v1 used it as the id directly", n)
	}
	// Non-canonical numbers are the same channel (strconv.ParseInt rule).
	for _, p := range []string{"/v1/channel/0717013/emotes/7tv.bttv.ffz", "/v1/channel/+717013/emotes/7tv.bttv.ffz"} {
		if c2, b2, _ := get(t, e, p); c2 != 200 || b2 != body {
			t.Errorf("%s: %d, body differs", p, c2)
		}
	}
	// An unknown numeric channel is not a 404: providers just have nothing.
	if c, b, _ := get(t, e, "/v1/channel/999999999/emotes/7tv.bttv.ffz"); c != 200 || b != "[]" {
		t.Errorf("unknown numeric channel: %d %s", c, b)
	}
	// "0" is not an id: it is resolved as a login (and does not exist).
	if c, b, _ := get(t, e, "/v1/channel/0/emotes/7tv"); c != 404 || b != `{"error":"User not found"}` {
		t.Errorf("channel 0: %d %s", c, b)
	}
}

func TestChannelCheckOrder(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	if c, b, _ := get(t, e, "/v1/channel/nosuchuser/emotes/foo"); c != 404 || b != `{"error":"User not found"}` {
		t.Errorf("user is checked before services: %d %s", c, b)
	}
	if c, b, _ := get(t, e, "/v1/channel/717013/emotes/foo"); c != 400 || b != `{"error":"Invalid service: foo"}` {
		t.Errorf("%d %s", c, b)
	}
	if c, b, h := get(t, e, "/v1/channel/not-a-login!/emotes/7tv"); c != 404 || b != `{"error":"User not found"}` || h.Get("Cache-Control") == "" {
		t.Errorf("invalid login: %d %s", c, b)
	}
}

func TestIdentifiers(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	code, body, h := get(t, e, "/v1/channel/141981764/id") // numeric: looked up by id
	if code != 200 || !strings.HasPrefix(body, `{"id":141981764,"login":"twitchdev","display_name":"TwitchDev","avatar":"`) {
		t.Fatalf("%d %s", code, body)
	}
	if !strings.HasPrefix(h.Get("Cache-Control"), "public, max-age=") || h.Get("Etag") == "" {
		t.Fatalf("headers %v", h)
	}
	if c, b, _ := get(t, e, "/v1/channel/ADIQ/id"); c != 200 || !strings.Contains(b, `"login":"adiq"`) {
		t.Fatalf("case-insensitive login: %d %s", c, b)
	}
	code, body, h = get(t, e, "/v1/channel/nosuchuser/id")
	if code != 404 || body != `{"error":"User not found"}` || h.Get("Cache-Control") != "public, max-age=60" {
		t.Fatalf("unknown user: %d %s %q", code, body, h.Get("Cache-Control"))
	}
	// A Twitch outage keeps the v1 answer but must not be cached.
	e.Upstream.SetFailing(emote.Twitch, true)
	code, body, h = get(t, e, "/v1/channel/someoneelse/id")
	if code != 404 || body != `{"error":"User not found"}` || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("outage: %d %s %q", code, body, h.Get("Cache-Control"))
	}
}

func TestProviderFailureIsInvisible(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	_, only7tv, _ := get(t, e, "/v1/global/emotes/7tv")
	e.Upstream.SetFailing(emote.BTTV, true)
	code, body, h := get(t, e, "/v1/global/emotes/7tv.bttv")
	if code != 200 || body != only7tv {
		t.Fatalf("%d, body differs from the 7tv-only body", code)
	}
	if cc := h.Get("Cache-Control"); cc != "public, max-age=5" {
		t.Fatalf("degraded response Cache-Control %q", cc)
	}
	if h.Get("X-Temotes-Degraded") != "" {
		t.Fatal("v1 must not grow new headers on failure")
	}
	e.Upstream.SetFailing(emote.SevenTV, true)
	e.Upstream.SetFailing(emote.Twitch, true)
	e.Upstream.SetFailing(emote.FFZ, true)
	if c, b, _ := get(t, e, "/v1/global/emotes/twitch.bttv.ffz"); c != 200 || b != "[]" {
		t.Fatalf("all failing: %d %s", c, b)
	}
}

func TestLegacyRouting(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	_, want, _ := get(t, e, "/v1/global/emotes/7tv")
	for _, p := range []string{"/V1/Global/Emotes/7TV", "/v1/global/emotes/7tv/", "/v1/GLOBAL/emotes/7tv/"} {
		if c, b, _ := get(t, e, p); c != 200 || b != want {
			t.Errorf("%s: %d (v1 matched case-insensitively and ignored a trailing slash)", p, c)
		}
	}
	if c, b, _ := get(t, e, "/V1/channel/ADIQ/ID"); c != 200 || !strings.Contains(b, `"id":717013`) {
		t.Errorf("/V1/channel/ADIQ/ID: %d %s", c, b)
	}
	for _, p := range []string{"/v1", "/v1/", "/v1/global/emotes", "/v1/global/emotes/7tv/extra"} {
		if c, b, _ := get(t, e, p); c != 404 || b != `{"error":"Not Found"}` {
			t.Errorf("%s: %d %s", p, c, b)
		}
	}
	w := e.Do(t, http.MethodPost, "/v1/global/emotes/7tv", nil)
	if w.Code != 404 || w.Body.String() != `{"error":"Not Found"}` {
		t.Errorf("POST: %d %s (v1 answered 404, not 405)", w.Code, w.Body)
	}
}
