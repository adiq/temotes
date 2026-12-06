package v2_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/klauspost/compress/zstd"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apitest"
	v2 "github.com/adiq/temotes/internal/httpapi/v2"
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
	if string(r.body) != `{"providers":[{"name":"twitch"},{"name":"7tv"},{"name":"bttv"},{"name":"ffz"}]}` {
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
		"/v2/global/emotes/7tv,7tv", "/v2/global/emotes/7tv.7TV", "/v2/global/emotes/kick",
		"/v2/global/emotes/all,7tv", "/v2/global/emotes/7tv,", "/v2/global/emotes/,7tv", "/v2/global/emotes/7tv,,bttv",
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
	problem(t, e, "/v2/channels/nosuchuser", 404)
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
	r := mustGet(t, e, "/v2/channels/ADIQ", 200)
	want := `{"id":"717013","login":"adiq","display_name":"adiq","avatar":"https://static-cdn.jtvnw.net/jtv_user_pictures/adiq-profile_image-9ffbecb81fdacbd8-300x300.png","platform":"twitch"}`
	if string(r.body) != want {
		t.Fatalf("%s", r.body)
	}
}

func TestFilters(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	all := decodeList(t, mustGet(t, e, "/v2/global/emotes/all", 200).body)

	check := func(q string, ok func(emote.Emote, emote.Image) bool) list {
		t.Helper()
		l := decodeList(t, mustGet(t, e, "/v2/global/emotes/all?"+q, 200).body)
		if len(l.Emotes) == 0 {
			t.Fatalf("%s: no emotes", q)
		}
		n := 0
		for _, p := range l.Providers {
			n += p.Count
		}
		if n != len(l.Emotes) {
			t.Fatalf("%s: counts %d vs %d", q, n, len(l.Emotes))
		}
		for _, em := range l.Emotes {
			if len(em.Images) == 0 {
				t.Fatalf("%s: emote %s without images", q, em.Code)
			}
			for _, im := range em.Images {
				if !ok(em, im) {
					t.Fatalf("%s: image %+v of %s", q, im, em.Code)
				}
			}
		}
		return l
	}
	check("formats=webp", func(_ emote.Emote, im emote.Image) bool { return im.Format == emote.FormatWEBP })
	check("formats=png,gif", func(_ emote.Emote, im emote.Image) bool {
		return im.Format == emote.FormatPNG || im.Format == emote.FormatGIF
	})
	check("theme=light", func(em emote.Emote, im emote.Image) bool {
		return em.Provider != emote.Twitch || im.Theme == emote.ThemeLight
	})
	check("scales=1,2", func(_ emote.Emote, im emote.Image) bool { return im.Scale <= 2 })
	check("animated=false", func(_ emote.Emote, im emote.Image) bool { return !im.Animated })
	pref := check("animated=true", func(em emote.Emote, im emote.Image) bool { return true })
	// animated=true: emotes with animated renditions keep only those.
	sawAnimated := false
	for _, em := range pref.Emotes {
		anim := slices.ContainsFunc(em.Images, func(im emote.Image) bool { return im.Animated })
		static := slices.ContainsFunc(em.Images, func(im emote.Image) bool { return !im.Animated })
		if anim && static {
			t.Fatalf("animated=true kept static renditions of %s", em.Code)
		}
		sawAnimated = sawAnimated || anim
	}
	if !sawAnimated || len(pref.Emotes) != len(all.Emotes) {
		t.Fatalf("animated=true must keep every emote (%d vs %d)", len(pref.Emotes), len(all.Emotes))
	}
	combo := check("formats=webp&scales=4&animated=false&theme=dark", func(em emote.Emote, im emote.Image) bool {
		return im.Format == emote.FormatWEBP && im.Scale == 4 && !im.Animated
	})
	if len(combo.Emotes) >= len(all.Emotes) {
		t.Fatal("combined filters filtered nothing")
	}
	// Filter canonicalisation: order of values does not matter.
	a := mustGet(t, e, "/v2/global/emotes/all?formats=png,webp&scales=2,1", 200)
	b := mustGet(t, e, "/v2/global/emotes/all?scales=1,2&formats=webp,png", 200)
	if !bytes.Equal(a.body, b.body) || a.h.Get("Etag") != b.h.Get("Etag") {
		t.Fatal("equivalent filters produced different responses")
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
		"/v2/channels/{channel}", "/v2/global/emotes/{providers}/{code}/image",
		"/v2/channels/{channel}/emotes/{providers}/{code}/image",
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
		"/v2/global/emotes/all":                        "EmoteList",
		"/v2/channels/adiq/emotes/all":                 "EmoteList",
		"/v2/channels/twitchdev/emotes/all?scales=1,4": "EmoteList",
		"/v2/channels/adiq":                            "Channel",
		"/v2/providers":                                "ProviderList",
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
	want, err := json.Marshal(es)
	if err != nil {
		t.Fatal(err)
	}
	if got := "[" + string(v2.Encode(es)) + "]"; got != string(want) {
		t.Fatalf("\n got: %s\nwant: %s", got, want)
	}
}
