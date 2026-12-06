package v2_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apitest"
	v2 "github.com/adiq/temotes/internal/httpapi/v2"
)

const xqcChannel = `{"id":"676","login":"xqc","display_name":"xQc","avatar":"https://files.kick.com/images/user/676/profile_image/conversion/931b4e8f-5445-427c-bd82-b473530390cc-thumb.webp","platform":"kick"}`

func hits(e *apitest.Env) map[emote.Provider]int64 {
	out := map[emote.Provider]int64{}
	for _, p := range []emote.Provider{emote.Twitch, emote.SevenTV, emote.BTTV, emote.FFZ, emote.Kick} {
		out[p] = e.Upstream.Hits(p)
	}
	return out
}

func TestKickChannel(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	r := mustGet(t, e, "/v2/channels/kick/xqc", 200)
	if string(r.body) != xqcChannel {
		t.Fatalf("%s", r.body)
	}
	if !bytes.Equal(mustGet(t, e, "/v2/channels/kick/XQC", 200).body, r.body) {
		t.Fatal("slugs are case-insensitive")
	}
	if n := e.Upstream.Hits(emote.Kick); n != 1 {
		t.Fatalf("%d kick requests", n)
	}
	// Unknown slugs: 404, negatively cached.
	for range 2 {
		w := e.Get(t, "/v2/channels/kick/nosuchchannel")
		if w.Code != 404 || w.Header().Get("Cache-Control") != "public, max-age=60" {
			t.Fatalf("unknown slug: %d %v", w.Code, w.Header())
		}
	}
	if n := e.Upstream.Hits(emote.Kick); n != 2 {
		t.Fatalf("%d kick requests after an unknown slug twice", n)
	}
	// Invalid slugs: 404 without asking Kick.
	for _, s := range []string{"a.b", "a%20b", "x~y", "0123456789012345678901234567890123456789x", "%C3%A4"} {
		if m := problem(t, e, "/v2/channels/kick/"+s, 404); m["detail"] != "channel not found" {
			t.Fatalf("%s: %v", s, m)
		}
		problem(t, e, "/v2/channels/kick/"+s+"/emotes/kick", 404)
	}
	// The "kick" slug is Kick's global document, not a channel.
	problem(t, e, "/v2/channels/kick/kick", 404)
	if n := e.Upstream.Hits(emote.Kick); n != 3 {
		t.Fatalf("%d kick requests after invalid slugs", n)
	}
	// Numeric input is a slug on Kick, never an id.
	problem(t, e, "/v2/channels/kick/676", 404)
}

func TestKickChannelEmotes(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	before := hits(e)
	// Cold: one request to Kick for the channel and its emotes.
	r := mustGet(t, e, "/v2/channels/kick/xqc/emotes/kick,7tv", 200)
	l := decodeList(t, r.body)
	if got := statusLine(l); got != "kick=ok 7tv=ok" {
		t.Fatalf("statuses %s", got)
	}
	if l.Channel == nil || l.Channel.ID != "676" || l.Channel.Platform != "kick" || l.Channel.DisplayName != "xQc" {
		t.Fatalf("channel %+v", l.Channel)
	}
	if l.Providers[0].Count != 25 || l.Providers[1].Count != 12 || len(l.Emotes) != 37 {
		t.Fatalf("counts %+v, %d emotes", l.Providers, len(l.Emotes))
	}
	k := l.Emotes[0]
	if k.ID != "1153261" || k.Code != "xqcLK" || k.Provider != emote.Kick || k.Animated || k.ZeroWidth || len(k.Images) != 1 ||
		k.Images[0] != (emote.Image{Scale: 1, Format: emote.FormatUnknown, URL: "https://files.kick.com/emotes/1153261/fullsize"}) {
		t.Fatalf("kick emote %+v", k)
	}
	if !bytes.Contains(r.body, []byte(`{"id":"1153261","code":"xqcLK","provider":"kick","images":[{"scale":1,"format":"unknown","url":"https://files.kick.com/emotes/1153261/fullsize"}]}`)) {
		t.Fatalf("kick emote encoding: %.400s", r.body)
	}
	if l.Emotes[25].Provider != emote.SevenTV || l.Emotes[25].Code != "peepoClap" {
		t.Fatalf("7tv emote %+v", l.Emotes[25])
	}
	if r.h.Get("Cache-Control") != "public, max-age=60, stale-while-revalidate=300" || r.h.Get(v2.DegradedHeader) != "" {
		t.Fatalf("headers %v", r.h)
	}
	after := hits(e)
	if after[emote.Kick]-before[emote.Kick] != 1 || after[emote.SevenTV]-before[emote.SevenTV] != 1 {
		t.Fatalf("cold: %v -> %v", before, after)
	}
	// Warm: no upstream request at all.
	for range 3 {
		if !bytes.Equal(mustGet(t, e, "/v2/channels/kick/xqc/emotes/kick,7tv", 200).body, r.body) {
			t.Fatal("warm body differs")
		}
	}
	if h := hits(e); h[emote.Kick] != after[emote.Kick] || h[emote.SevenTV] != after[emote.SevenTV] {
		t.Fatalf("warm: %v -> %v", after, h)
	}

	// all-experimental: everything, Twitch-only providers not found
	// without asking them; all: Kick excluded.
	l = decodeList(t, mustGet(t, e, "/v2/channels/kick/xqc/emotes/all-experimental", 200).body)
	if got := statusLine(l); got != "twitch=not_found 7tv=ok bttv=not_found ffz=not_found kick=ok" {
		t.Fatalf("all-experimental: %s", got)
	}
	l = decodeList(t, mustGet(t, e, "/v2/channels/kick/xqc/emotes/all", 200).body)
	if got := statusLine(l); got != "twitch=not_found 7tv=ok bttv=not_found ffz=not_found" {
		t.Fatalf("all: %s", got)
	}
	if h := hits(e); h[emote.Kick] != after[emote.Kick] || h[emote.BTTV] != before[emote.BTTV] || h[emote.FFZ] != before[emote.FFZ] || h[emote.Twitch] != before[emote.Twitch] {
		t.Fatalf("Twitch-only providers or Kick were asked: %v -> %v", after, h)
	}

	// Kick on a Twitch channel: not found, never asked.
	l = decodeList(t, mustGet(t, e, "/v2/channels/adiq/emotes/kick", 200).body)
	if got := statusLine(l); got != "kick=not_found" || len(l.Emotes) != 0 {
		t.Fatalf("kick on twitch: %s", got)
	}
	l = decodeList(t, mustGet(t, e, "/v2/channels/twitch/adiq/emotes/all-experimental", 200).body)
	if got := statusLine(l); got != "twitch=ok 7tv=ok bttv=ok ffz=not_found kick=not_found" {
		t.Fatalf("all-experimental on twitch: %s", got)
	}
	if h := hits(e); h[emote.Kick] != after[emote.Kick] {
		t.Fatalf("kick asked for a Twitch channel: %v", h)
	}
}

func TestKickGlobal(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	l := decodeList(t, mustGet(t, e, "/v2/global/emotes/kick", 200).body)
	if got := statusLine(l); got != "kick=ok" || l.Providers[0].Count != 130 || l.Emotes[0].Code != "asmonSmash" || l.Emotes[64].Code != "emojiAngel" {
		t.Fatalf("%s %+v", got, l.Providers)
	}
	l = decodeList(t, mustGet(t, e, "/v2/global/emotes/all-experimental", 200).body)
	if got := statusLine(l); got != "twitch=ok 7tv=ok bttv=ok ffz=ok kick=ok" {
		t.Fatal(got)
	}
	if got := statusLine(decodeList(t, mustGet(t, e, "/v2/global/emotes/ALL", 200).body)); got != "twitch=ok 7tv=ok bttv=ok ffz=ok" {
		t.Fatal(got)
	}
	if got := statusLine(decodeList(t, mustGet(t, e, "/v2/global/emotes/kick.7tv", 200).body)); got != "kick=ok 7tv=ok" {
		t.Fatal(got)
	}
	if n := e.Upstream.Hits(emote.Kick); n != 1 {
		t.Fatalf("%d kick requests", n)
	}
}

// Kick emotes keep their one image under the default selection, every
// format preference and formats=all; scales and animated=false remain hard
// filters.
func TestKickSelection(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	def := mustGet(t, e, "/v2/global/emotes/kick", 200).body
	for _, q := range []string{"formats=webp", "formats=avif,png", "formats=all", "formats=all&theme=all", "animated=false", "scales=1", "theme=light", "animated=true"} {
		l := decodeList(t, mustGet(t, e, "/v2/global/emotes/kick?"+q, 200).body)
		if l.Providers[0].Count != 130 || len(l.Emotes) != 130 {
			t.Fatalf("%s: %d emotes", q, len(l.Emotes))
		}
		for _, em := range l.Emotes {
			if len(em.Images) != 1 || em.Images[0].Format != emote.FormatUnknown || em.Images[0].Scale != 1 {
				t.Fatalf("%s: %+v", q, em)
			}
		}
	}
	if !bytes.Equal(mustGet(t, e, "/v2/global/emotes/kick?formats=webp", 200).body, def) {
		t.Fatal("a format preference changed the Kick list")
	}
	if l := decodeList(t, mustGet(t, e, "/v2/global/emotes/kick?scales=2,4", 200).body); l.Providers[0].Count != 0 || len(l.Emotes) != 0 {
		t.Fatalf("scales=2,4: %d", len(l.Emotes))
	}
}

func TestKickImage(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	loc := func(path string) string {
		t.Helper()
		w := e.Get(t, path)
		if w.Code != 307 || w.Header().Get("Cache-Control") != "public, max-age=86400" {
			t.Fatalf("GET %s: %d %v %s", path, w.Code, w.Header(), w.Body)
		}
		return w.Header().Get("Location")
	}
	const xqcL = "https://files.kick.com/emotes/1082636/fullsize"
	for _, p := range []string{
		"/v2/channels/kick/xqc/emotes/kick/xqcL/image",
		"/v2/channels/kick/xqc/emotes/all-experimental/xqcL/image",
		"/v2/channels/kick/xqc/emotes/7tv,kick/xqcL/image?scale=1&animated=false&theme=light",
	} {
		if got := loc(p); got != xqcL {
			t.Fatalf("%s: %s", p, got)
		}
	}
	// 7TV first when listed first.
	if got := loc("/v2/channels/kick/xqc/emotes/7tv,kick/peepoClap/image"); got == "" || bytes.Contains([]byte(got), []byte("kick.com")) {
		t.Fatal(got)
	}
	if got := loc("/v2/global/emotes/kick/emojiAngel/image"); got != "https://files.kick.com/emotes/1730752/fullsize" {
		t.Fatal(got)
	}
	// One image only: any explicit format or another scale is a 404.
	for _, q := range []string{"format=webp", "format=png", "scale=2", "scale=4"} {
		problem(t, e, "/v2/channels/kick/xqc/emotes/kick/xqcL/image?"+q, 404)
	}
	problem(t, e, "/v2/channels/kick/xqc/emotes/kick/nosuch/image", 404)
	problem(t, e, "/v2/channels/kick/xqc/emotes/all/xqcL/image", 404) // all excludes kick
	problem(t, e, "/v2/channels/youtube/xqc/emotes/kick/xqcL/image", 404)
	if n := e.Upstream.Hits(emote.Kick); n != 2 { // channel document + global document
		t.Fatalf("%d kick requests", n)
	}
}

// The platform-explicit Twitch routes answer exactly like the legacy ones
// and share their cache entries.
func TestTwitchPlatformRoutesMatchLegacy(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	for _, q := range []string{"all", "7tv,bttv", "all?formats=all", "twitch?theme=light&scales=1,2", "all-experimental"} {
		a := mustGet(t, e, "/v2/channels/adiq/emotes/"+q, 200)
		n := e.Responses.Len()
		b := mustGet(t, e, "/v2/channels/twitch/adiq/emotes/"+q, 200)
		if !bytes.Equal(a.body, b.body) || a.h.Get("Etag") != b.h.Get("Etag") || a.h.Get("Cache-Control") != b.h.Get("Cache-Control") {
			t.Fatalf("%s: legacy and platform routes differ", q)
		}
		if e.Responses.Len() != n {
			t.Fatalf("%s: the platform route did not share the response cache entry", q)
		}
	}
	for _, q := range []string{"all/Bedge/image", "7tv/Bedge/image?scale=2&format=avif", "twitch/Kappa/image"} {
		a, b := e.Get(t, "/v2/channels/adiq/emotes/"+q), e.Get(t, "/v2/channels/twitch/adiq/emotes/"+q)
		if a.Code != b.Code || a.Header().Get("Location") != b.Header().Get("Location") || !bytes.Equal(a.Body.Bytes(), b.Body.Bytes()) {
			t.Fatalf("%s: %d %q vs %d %q", q, a.Code, a.Header().Get("Location"), b.Code, b.Header().Get("Location"))
		}
	}
	// Disabling Kick does not change any stable response.
	off := apitest.New(t, apitest.Options{Env: map[string]string{"KICK_ENABLED": "false"}})
	for _, p := range []string{"/v2/global/emotes/all", "/v2/channels/adiq/emotes/all", "/v2/channels/twitch/adiq/emotes/7tv,ffz?formats=avif", "/v2/channels/twitch/adiq"} {
		a, b := mustGet(t, e, p, 200), mustGet(t, off, p, 200)
		if !bytes.Equal(a.body, b.body) || a.h.Get("Etag") != b.h.Get("Etag") {
			t.Fatalf("%s differs with KICK_ENABLED=false", p)
		}
	}
}

func TestPlatformRouting(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	for _, tc := range []struct {
		path   string
		status int
		detail string // problem detail, for errors
		kick   int64  // kick requests the path may cause (cumulative)
	}{
		// 4 segments under /v2: the channel route.
		{"/v2/channels/kick/xqc", 200, "", 1},
		{"/v2/channels/twitch/adiq", 200, "", 1},
		// 5: the legacy (Twitch) list route; a Twitch channel named kick
		// or twitch, never Kick.
		{"/v2/channels/kick/emotes/7tv", 404, "channel not found", 1},
		{"/v2/channels/twitch/emotes/7tv", 404, "channel not found", 1},
		{"/v2/channels/kick/xqc/emotes", 404, "no such route", 1},
		// 6: the platform list route.
		{"/v2/channels/kick/xqc/emotes/kick", 200, "", 1},
		{"/v2/channels/twitch/adiq/emotes/7tv", 200, "", 1},
		{"/v2/channels/kick/emotes/emotes/kick", 404, "channel not found", 2}, // Kick slug "emotes"
		{"/v2/channels/youtube/adiq/emotes/7tv", 404, "unknown platform", 2},
		{"/v2/channels/Kick/xqc/emotes/kick", 404, "unknown platform", 2},
		{"/v2/channels/kick/xqc/emote/kick", 404, "no such route", 2},
		// 7: the legacy image route (a Twitch channel named kick).
		{"/v2/channels/kick/emotes/kick/xqcL/image", 404, "channel not found", 2},
		{"/v2/channels/adiq/emotes/7tv/Bedge/image", 307, "", 2},
		{"/v2/channels/twitch/adiq/emotes/7tv/image", 404, "no such route", 2},
		// 8: the platform image route.
		{"/v2/channels/kick/xqc/emotes/kick/xqcL/image", 307, "", 2},
		{"/v2/channels/twitch/adiq/emotes/7tv/Bedge/image", 307, "", 2},
		{"/v2/channels/kick/xqc/emotes/kick/xqcL/img", 404, "no such route", 2},
		{"/v2/channels/kick/xqc/emotes/kick/xqcL/image/x", 404, "no such route", 2},
	} {
		w := e.Get(t, tc.path)
		if w.Code != tc.status {
			t.Fatalf("%s: %d, want %d: %s", tc.path, w.Code, tc.status, w.Body)
		}
		if tc.detail != "" {
			var m map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &m)
			if m["detail"] != tc.detail {
				t.Fatalf("%s: detail %v, want %q", tc.path, m["detail"], tc.detail)
			}
		}
		if n := e.Upstream.Hits(emote.Kick); n != tc.kick {
			t.Fatalf("%s: %d kick requests, want %d", tc.path, n, tc.kick)
		}
	}
	if w := e.Do(t, http.MethodPost, "/v2/channels/kick/xqc/emotes/kick", nil); w.Code != 405 {
		t.Fatalf("POST: %d", w.Code)
	}
}

func TestKickDisabled(t *testing.T) {
	e := apitest.New(t, apitest.Options{Env: map[string]string{"KICK_ENABLED": "false"}})
	if r := mustGet(t, e, "/v2/providers", 200); string(r.body) != `{"providers":[{"name":"twitch"},{"name":"7tv"},{"name":"bttv"},{"name":"ffz"}]}` {
		t.Fatalf("%s", r.body)
	}
	if m := problem(t, e, "/v2/global/emotes/kick", 400); !bytes.Contains([]byte(m["detail"].(string)), []byte("providers")) {
		t.Fatal(m)
	}
	problem(t, e, "/v2/channels/adiq/emotes/7tv,kick", 400)
	for _, p := range []string{"/v2/channels/kick/xqc", "/v2/channels/kick/xqc/emotes/7tv", "/v2/channels/kick/xqc/emotes/7tv/x/image"} {
		if m := problem(t, e, p, 404); m["detail"] != "unknown platform" {
			t.Fatalf("%s: %v", p, m)
		}
	}
	for _, scope := range []string{"/v2/global/emotes/", "/v2/channels/adiq/emotes/", "/v2/channels/twitch/adiq/emotes/"} {
		a, b := mustGet(t, e, scope+"all", 200), mustGet(t, e, scope+"all-experimental", 200)
		if !bytes.Equal(a.body, b.body) {
			t.Fatalf("%s: all-experimental != all", scope)
		}
	}
	// The document still describes Kick (it is generated without a
	// configuration), but the served one lists only what is enabled.
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []any `json:"enum"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(mustGet(t, e, "/v2/openapi.json", 200).body, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Components.Schemas["Channel"].Properties["platform"].Enum; len(got) != 1 || got[0] != "twitch" {
		t.Fatalf("platform enum %v", got)
	}
	if n := e.Upstream.Hits(emote.Kick); n != 0 {
		t.Fatalf("%d kick requests", n)
	}
}

// A failing Kick never affects other providers or v1; a known channel is
// served stale (degraded) while Kick keeps failing.
func TestKickFailureIsolation(t *testing.T) {
	clk := apitest.NewFakeClock()
	e := apitest.New(t, apitest.Options{Clock: clk})
	v1Before := mustGet(t, e, "/v1/global/emotes/all", 200).body
	mustGet(t, e, "/v2/channels/kick/xqc/emotes/kick,7tv", 200)

	// An anti-bot page instead of JSON, and 503s.
	e.Upstream.Override("kick/emotes_kick.json", []byte("<!DOCTYPE html><html><body>Just a moment...</body></html>"))
	r := mustGet(t, e, "/v2/global/emotes/all-experimental", 200)
	if got := statusLine(decodeList(t, r.body)); got != "twitch=ok 7tv=ok bttv=ok ffz=ok kick=unavailable" || r.h.Get(v2.DegradedHeader) != "true" {
		t.Fatalf("html: %s", got)
	}
	e.Upstream.SetFailing(emote.Kick, true)
	if got := statusLine(decodeList(t, mustGet(t, e, "/v2/global/emotes/7tv,kick,bttv", 200).body)); got != "7tv=ok kick=unavailable bttv=ok" {
		t.Fatalf("503: %s", got)
	}
	// An unknown channel cannot be resolved without Kick.
	problem(t, e, "/v2/channels/kick/someoneelse/emotes/7tv", 503)
	// Stable answers and v1 are untouched.
	if got := statusLine(decodeList(t, mustGet(t, e, "/v2/channels/adiq/emotes/all", 200).body)); got != "twitch=ok 7tv=ok bttv=ok ffz=not_found" {
		t.Fatal(got)
	}
	if !bytes.Equal(mustGet(t, e, "/v1/global/emotes/all", 200).body, v1Before) {
		t.Fatal("v1 changed")
	}
	// Past the hard TTL the known channel is served stale.
	clk.Advance(6*300*time.Second + time.Second)
	r = mustGet(t, e, "/v2/channels/kick/xqc/emotes/kick,7tv", 200)
	l := decodeList(t, r.body)
	if got := statusLine(l); got != "kick=degraded 7tv=ok" || l.Providers[0].Count != 25 || l.Channel.ID != "676" || r.h.Get(v2.DegradedHeader) != "true" {
		t.Fatalf("stale: %s %+v", got, l.Providers)
	}
	// Recovery.
	e.Upstream.SetFailing(emote.Kick, false)
	e.Upstream.Override("kick/emotes_kick.json", nil)
	if got := statusLine(decodeList(t, mustGet(t, e, "/v2/global/emotes/kick", 200).body)); got != "kick=ok" {
		t.Fatal(got)
	}
}

// Real Kick responses validate against the generated document.
func TestKickResponsesMatchSchema(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	oapi, err := v2.OpenAPI(v2.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	reg := oapi.Components.Schemas
	for path, schema := range map[string]string{
		"/v2/channels/kick/xqc":                              "Channel",
		"/v2/channels/kick/xqc/emotes/all-experimental":      "EmoteList",
		"/v2/channels/kick/xqc/emotes/kick?formats=all":      "EmoteList",
		"/v2/channels/twitch/adiq/emotes/all-experimental":   "EmoteList",
		"/v2/global/emotes/all-experimental":                 "EmoteList",
		"/v2/global/emotes/kick?formats=webp&animated=false": "EmoteList",
		"/v2/providers": "ProviderList",
		"/v2/channels/twitch/adiq/emotes/7tv?formats=avif,png":   "EmoteList",
		"/v2/channels/kick/xqc/emotes/7tv,kick,bttv?scales=1,4":  "EmoteList",
		"/v2/channels/kick/xqc/emotes/ffz":                       "EmoteList",
		"/v2/global/emotes/kick.twitch?theme=all&formats=all":    "EmoteList",
		"/v2/channels/twitch/twitchdev/emotes/all-experimental":  "EmoteList",
		"/v2/channels/kick/xqc/emotes/kick?scales=2":             "EmoteList",
		"/v2/channels/kick/XQC/emotes/KICK.7TV?animated=true":    "EmoteList",
		"/v2/channels/kick/xqc/emotes/twitch,bttv,ffz?scales=1":  "EmoteList",
		"/v2/channels/twitch/717013/emotes/kick,ffz?formats=all": "EmoteList",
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
}
