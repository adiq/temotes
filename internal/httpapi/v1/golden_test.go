package v1_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/adiq/temotes/internal/httpapi/apitest"
)

var update = flag.Bool("update", false, "rewrite testdata/golden/v1/local_*.json from the current output")

// The production goldens (testdata/golden/v1/*.json except local_*) were
// recorded from the previous implementation; the upstream fixtures were
// recorded minutes apart. The differences below are INTENDED (or upstream
// data drift that was investigated) and are asserted explicitly.
const (
	// cmpExact: byte-identical.
	cmpExact = iota
	// cmp7TV: 7TV order now follows the v4 API, so the arrays are compared
	// as multisets of byte-identical elements.
	cmp7TV
	// cmpFFZGlobal: FFZ global now contains only the default sets; the
	// emotes of the non-default (supporter effect) set disappear, the rest
	// is byte-identical and in the same order.
	cmpFFZGlobal
	// cmpTwitch: the Twitch fixtures are synthetic: only shape and URL
	// pattern can be compared, plus every emote we emit must appear
	// byte-identically in the production golden.
	cmpTwitch
)

// ffzRemoved are the emotes of FFZ global set 1532818, which is not in
// default_sets.
var ffzRemoved = []string{"ffzHyper", "ffzRainbow", "ffzBounce", "ffzJam", "ffzSlide", "ffzLeave", "ffzArrive", "ffzSpin"}

// sevenTVGlobalDrift documents a genuine upstream change between the
// production recording and the fixture (verified against the live 7TV v3
// and v4 APIs, which both agree with the fixture): the global "7Cinema"
// alias now points at emote 01M7E6AF64KKE728WCMJQ8M9R1 (was
// 01GKMVYF2R0001Z57CXTFK3EH7) and "xdx" was added to the global set.
var sevenTVGlobalDrift = struct {
	removed, added []string // emote ids
}{
	removed: []string{"01GKMVYF2R0001Z57CXTFK3EH7"},
	added:   []string{"01M7E6AF64KKE728WCMJQ8M9R1", "01M6CBXQYS7YZ9DSBPC9RXQ6MR"},
}

func goldenDir(t *testing.T) string {
	return filepath.Join(apitest.RepoRoot(t), "testdata", "golden", "v1")
}

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(goldenDir(t), name))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimRight(b, "\n")
}

// elements splits a JSON array into its raw (byte-exact) elements.
func elements(t *testing.T, b []byte) []string {
	t.Helper()
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("not a JSON array: %v\n%.300s", err, b)
	}
	out := make([]string, len(raw))
	for i, r := range raw {
		out[i] = string(r)
	}
	return out
}

func codeOf(t *testing.T, el string) string {
	var e struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(el), &e); err != nil {
		t.Fatal(err)
	}
	return e.Code
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

var twitchURL = regexp.MustCompile(`^https://static-cdn\.jtvnw\.net/emoticons/v2/[A-Za-z0-9_]+/default/(light|dark)/(1\.0|2\.0|3\.0)$`)

// checkTwitchShape validates one v1 Twitch emote element.
func checkTwitchShape(t *testing.T, el string) {
	t.Helper()
	var e struct {
		Provider *int    `json:"provider"`
		Code     *string `json:"code"`
		URLs     []struct {
			Size string `json:"size"`
			URL  string `json:"url"`
		} `json:"urls"`
	}
	dec := json.NewDecoder(strings.NewReader(el))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil || e.Provider == nil || *e.Provider != 0 || e.Code == nil || len(e.URLs) == 0 {
		t.Fatalf("bad twitch element %s (%v)", el, err)
	}
	if !strings.HasPrefix(el, `{"provider":0,"code":`) {
		t.Fatalf("key order: %s", el)
	}
	want := map[string]string{"1x": "1.0", "2x": "2.0", "4x": "3.0"}
	last := ""
	for _, u := range e.URLs {
		m := twitchURL.FindStringSubmatch(u.URL)
		if m == nil || want[u.Size] != m[2] || u.Size <= last {
			t.Fatalf("bad twitch url %q (size %q) in %s", u.URL, u.Size, el)
		}
		last = u.Size
	}
}

func TestProductionGoldens(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	cases := []struct {
		golden string
		path   string
		status int
		cmp    int
	}{
		{"global_emotes_7tv.json", "/v1/global/emotes/7tv", 200, cmp7TV},
		{"global_emotes_bttv.json", "/v1/global/emotes/bttv", 200, cmpExact},
		{"global_emotes_ffz.json", "/v1/global/emotes/ffz", 200, cmpFFZGlobal},
		{"global_emotes_twitch.json", "/v1/global/emotes/twitch", 200, cmpTwitch},
		{"channel_adiq_emotes_7tv.json", "/v1/channel/adiq/emotes/7tv", 200, cmp7TV},
		{"channel_adiq_emotes_bttv.json", "/v1/channel/adiq/emotes/bttv", 200, cmpExact},
		{"channel_adiq_emotes_twitch.json", "/v1/channel/adiq/emotes/twitch", 200, cmpExact},
		{"channel_71092938_emotes_ffz.json", "/v1/channel/71092938/emotes/ffz", 200, cmpExact},
		{"channel_adiq_id.json", "/v1/channel/adiq/id", 200, cmpExact},
		{"error_duplicate_services.json", "/v1/global/emotes/7tv.7tv", 400, cmpExact},
		{"error_invalid_service.json", "/v1/global/emotes/foo", 400, cmpExact},
		{"error_not_found.json", "/v1/nope", 404, cmpExact},
		{"error_user_not_found.json", "/v1/channel/thisuserdoesnotexist42/emotes/7tv", 404, cmpExact},
	}
	for _, c := range cases {
		t.Run(c.golden, func(t *testing.T) {
			w := e.Get(t, c.path)
			if w.Code != c.status {
				t.Fatalf("status %d; want %d\n%s", w.Code, c.status, w.Body)
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type %q", ct)
			}
			got, want := w.Body.Bytes(), readGolden(t, c.golden)
			switch c.cmp {
			case cmpExact:
				if !bytes.Equal(got, want) {
					t.Fatalf("body differs from production golden\n got: %.500s\nwant: %.500s", got, want)
				}
			case cmp7TV:
				g, w := elements(t, got), elements(t, want)
				if c.path == "/v1/global/emotes/7tv" {
					w = slices.DeleteFunc(w, func(el string) bool { return containsAny(el, sevenTVGlobalDrift.removed) })
					n := len(g)
					g = slices.DeleteFunc(g, func(el string) bool { return containsAny(el, sevenTVGlobalDrift.added) })
					if n-len(g) != len(sevenTVGlobalDrift.added) {
						t.Fatalf("expected the drifted 7TV emotes %v in the output", sevenTVGlobalDrift.added)
					}
				}
				slices.Sort(g)
				slices.Sort(w)
				if !slices.Equal(g, w) {
					t.Fatalf("7TV emotes differ as multisets (%d vs %d elements)", len(g), len(w))
				}
			case cmpFFZGlobal:
				w := elements(t, want)
				kept := slices.DeleteFunc(slices.Clone(w), func(el string) bool { return slices.Contains(ffzRemoved, codeOf(t, el)) })
				if len(w)-len(kept) != len(ffzRemoved) {
					t.Fatalf("golden no longer holds the %d non-default-set emotes", len(ffzRemoved))
				}
				if g := elements(t, got); !slices.Equal(g, kept) {
					t.Fatalf("FFZ global differs beyond the removed non-default set\n got: %v\nwant: %v", g, kept)
				}
			case cmpTwitch:
				g, w := elements(t, got), elements(t, want)
				if len(g) == 0 {
					t.Fatal("no twitch emotes")
				}
				for _, el := range w {
					checkTwitchShape(t, el)
				}
				for _, el := range g {
					checkTwitchShape(t, el)
					if !slices.Contains(w, el) {
						t.Errorf("emitted twitch emote not byte-identical to any production element: %s", el)
					}
				}
			}
		})
	}
}

// TestGoldenHTMLEscaping pins the encoding/json HTML escaping v1 inherited
// from Fiber: the production golden escapes "&" and we match it.
func TestGoldenHTMLEscaping(t *testing.T) {
	bs := `\` // a lone backslash, kept out of escape sequences in source
	for _, f := range []string{"global_emotes_bttv.json", "global_emotes_twitch.json"} {
		b := readGolden(t, f)
		if !bytes.Contains(b, []byte(bs+"u0026")) && !bytes.Contains(b, []byte(bs+"u003c")) {
			t.Fatalf("%s: expected HTML-escaped characters in the production golden", f)
		}
	}
}

// localCases are the inputs whose current v1 output is pinned byte for
// byte in testdata/golden/v1/local_*.json (regenerate with -update).
var localCases = []struct{ name, path string }{
	{"global_emotes_all", "/v1/global/emotes/all"},
	{"global_emotes_twitch", "/v1/global/emotes/twitch"},
	{"global_emotes_7tv", "/v1/global/emotes/7tv"},
	{"global_emotes_bttv", "/v1/global/emotes/bttv"},
	{"global_emotes_ffz", "/v1/global/emotes/ffz"},
	{"global_emotes_ffz_bttv_7tv", "/v1/global/emotes/FFZ.bttv.7tv"},
	{"channel_adiq_emotes_all", "/v1/channel/adiq/emotes/all"},
	{"channel_717013_emotes_all", "/v1/channel/717013/emotes/all"},
	{"channel_adiq_emotes_7tv", "/v1/channel/adiq/emotes/7tv"},
	{"channel_twitchdev_emotes_twitch", "/v1/channel/twitchdev/emotes/twitch"},
	{"channel_22484632_emotes_bttv", "/v1/channel/22484632/emotes/bttv"},
	{"channel_71092938_emotes_ffz", "/v1/channel/71092938/emotes/ffz"},
	{"channel_adiq_id", "/v1/channel/adiq/id"},
	{"channel_141981764_id", "/v1/channel/141981764/id"},
	{"error_duplicate_services", "/v1/global/emotes/7tv.bttv.7tv"},
	{"error_all_and_other", "/v1/global/emotes/all.7tv"},
	{"error_invalid_service", "/v1/global/emotes/7tv.kick"},
	{"error_user_not_found", "/v1/channel/nosuchuser/id"},
	{"error_emote_required", "/v1/channel/adiq/emotes/7tv/proxy"},
	{"error_invalid_size", "/v1/channel/adiq/emotes/7tv/proxy?emote=Bedge&size=5x"},
	{"error_emote_not_found", "/v1/channel/adiq/emotes/7tv/proxy?emote=bedge"},
	{"error_not_found", "/v1/channel/adiq"},
}

func TestLocalGoldens(t *testing.T) {
	e := apitest.New(t, apitest.Options{})
	for _, c := range localCases {
		t.Run(c.name, func(t *testing.T) {
			w := e.Get(t, c.path)
			path := filepath.Join(goldenDir(t), "local_"+c.name+".json")
			if *update {
				if err := os.WriteFile(path, w.Body.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update to create)", err)
			}
			if !bytes.Equal(w.Body.Bytes(), want) {
				t.Fatalf("%s: output changed\n got: %.400s\nwant: %.400s", c.path, w.Body.Bytes(), want)
			}
			if w.Code >= 400 && w.Header().Get("Cache-Control") == "" {
				t.Fatalf("error without Cache-Control")
			}
		})
	}
}
