package v2

import (
	"fmt"
	"testing"

	"github.com/adiq/temotes/internal/emote"
)

func img(scale int, f emote.Format, animated bool, th emote.Theme) emote.Image {
	return emote.Image{Scale: scale, Format: f, Animated: animated, Theme: th, URL: fmt.Sprintf("%d/%s/%v/%s", scale, f, animated, th)}
}

func urls(imgs []emote.Image) string {
	s := ""
	for i, im := range imgs {
		if i > 0 {
			s += " "
		}
		s += im.URL
	}
	return s
}

// Synthetic emotes shaped like each provider's normalisation, covering
// cases the fixtures lack (animated FFZ emotes, single-theme Twitch emotes).
var (
	ffzAnimated = emote.Emote{Provider: emote.FFZ, Animated: true, Images: []emote.Image{
		img(1, emote.FormatWEBP, true, ""), img(1, emote.FormatPNG, false, ""),
		img(2, emote.FormatWEBP, true, ""), img(2, emote.FormatPNG, false, ""),
	}}
	ffzStatic  = emote.Emote{Provider: emote.FFZ, Images: []emote.Image{img(1, emote.FormatPNG, false, ""), img(4, emote.FormatPNG, false, "")}}
	twitchAnim = emote.Emote{Provider: emote.Twitch, Animated: true, Images: []emote.Image{
		img(1, emote.FormatGIF, true, emote.ThemeLight), img(1, emote.FormatGIF, true, emote.ThemeDark),
		img(1, emote.FormatPNG, false, emote.ThemeLight), img(1, emote.FormatPNG, false, emote.ThemeDark),
	}}
	twitchLightOnly = emote.Emote{Provider: emote.Twitch, Images: []emote.Image{img(1, emote.FormatPNG, false, emote.ThemeLight), img(2, emote.FormatPNG, false, emote.ThemeLight)}}
	sevenAnim       = emote.Emote{Provider: emote.SevenTV, Animated: true, Images: []emote.Image{
		img(1, emote.FormatWEBP, false, ""), img(1, emote.FormatWEBP, true, ""), img(1, emote.FormatAVIF, false, ""),
		img(1, emote.FormatAVIF, true, ""), img(1, emote.FormatGIF, true, ""), img(1, emote.FormatPNG, false, ""),
	}}
)

func filter(t *testing.T, prefs []emote.Format, mod func(*Filter)) Filter {
	t.Helper()
	var f Filter
	for _, p := range prefs {
		if !f.AddPref(p) {
			t.Fatalf("AddPref(%s)", p)
		}
	}
	if mod != nil {
		mod(&f)
	}
	return f.Canonical()
}

func TestSelect(t *testing.T) {
	static := func(f *Filter) { f.Animated = AnimatedFalse }
	for i, tc := range []struct {
		e     emote.Emote
		f     Filter
		want  string
		image ImagePref
		red   string // SelectImage result ("" = none)
	}{
		{ffzAnimated, filter(t, nil, nil), "1/webp/true/ 2/webp/true/", ImagePref{Animated: true}, "2/webp/true/"},
		{ffzAnimated, filter(t, nil, static), "1/png/false/ 2/png/false/", ImagePref{}, "2/png/false/"},
		{ffzStatic, filter(t, nil, nil), "1/png/false/ 4/png/false/", ImagePref{Animated: true}, "4/png/false/"},
		{twitchAnim, filter(t, nil, nil), "1/gif/true/dark", ImagePref{Animated: true}, "1/gif/true/dark"},
		{twitchAnim, filter(t, []emote.Format{emote.FormatPNG}, nil), "1/png/false/dark", ImagePref{Animated: true, Format: emote.FormatPNG}, "1/png/false/dark"},
		{twitchAnim, filter(t, nil, func(f *Filter) { f.Theme = ThemeLight }), "1/gif/true/light", ImagePref{Animated: true, Theme: emote.ThemeLight}, "1/gif/true/light"},
		{twitchAnim, filter(t, nil, func(f *Filter) { f.Theme = ThemeAll }), "1/gif/true/light 1/gif/true/dark", ImagePref{Format: emote.FormatGIF}, ""},
		// An emote without the wanted theme keeps the one it has.
		{twitchLightOnly, filter(t, nil, nil), "1/png/false/light 2/png/false/light", ImagePref{Animated: true}, "2/png/false/light"},
		// Ordered preference with fallback to the provider default.
		{sevenAnim, filter(t, []emote.Format{emote.FormatAVIF, emote.FormatWEBP}, nil), "1/avif/true/", ImagePref{Animated: true, Format: emote.FormatAVIF}, "1/avif/true/"},
		{sevenAnim, filter(t, []emote.Format{emote.FormatPNG, emote.FormatGIF}, nil), "1/png/false/", ImagePref{Animated: true, Format: emote.FormatPNG}, "1/png/false/"},
		{sevenAnim, filter(t, []emote.Format{emote.FormatGIF}, static), "1/webp/false/", ImagePref{Format: emote.FormatGIF}, ""},
		{ffzStatic, filter(t, []emote.Format{emote.FormatAVIF, emote.FormatWEBP}, nil), "1/png/false/ 4/png/false/", ImagePref{Animated: true, Format: emote.FormatAVIF}, ""},
		// formats=all.
		{sevenAnim, filter(t, nil, func(f *Filter) { f.AllFormats = true }), urls(sevenAnim.Images), ImagePref{Animated: true, Scale: 2}, ""},
		{sevenAnim, filter(t, nil, func(f *Filter) { f.AllFormats, f.Animated = true, AnimatedTrue }), "1/webp/true/ 1/avif/true/ 1/gif/true/", ImagePref{Animated: true, Scale: 1}, "1/webp/true/"},
		{sevenAnim, filter(t, nil, func(f *Filter) { f.AllFormats, f.Animated = true, AnimatedFalse }), "1/webp/false/ 1/avif/false/ 1/png/false/", ImagePref{Scale: 1}, "1/webp/false/"},
		// Scales are a hard filter.
		{ffzStatic, filter(t, nil, func(f *Filter) { f.Scales = 1 << 1 }), "", ImagePref{Scale: 2}, ""},
	} {
		if got := urls(tc.f.Select(&tc.e, nil)); got != tc.want {
			t.Errorf("%d: Select = %q; want %q", i, got, tc.want)
		}
		got := ""
		if im, ok := SelectImage(&tc.e, tc.image); ok {
			got = im.URL
		}
		if got != tc.red {
			t.Errorf("%d: SelectImage = %q; want %q", i, got, tc.red)
		}
	}
	// Apply drops emotes left without images, keeps emotes that had none.
	es := Filter{Scales: 1 << 1}.Apply([]emote.Emote{ffzStatic, {Code: "noimg"}, ffzAnimated})
	if len(es) != 2 || es[0].Code != "noimg" || len(es[1].Images) != 1 {
		t.Fatalf("Apply: %+v", es)
	}
	if len(ffzAnimated.Images) != 4 {
		t.Fatal("Apply modified its input")
	}
}

func TestFilterKey(t *testing.T) {
	var f Filter
	if !f.AddPref(emote.FormatPNG) || !f.AddPref(emote.FormatWEBP) || f.AddPref(emote.FormatPNG) || f.AddPref("bmp") {
		t.Fatal("AddPref")
	}
	var g Filter
	g.AddPref(emote.FormatWEBP)
	g.AddPref(emote.FormatPNG)
	keys := map[uint64]Filter{}
	for _, x := range []Filter{
		{}, f, g, {AllFormats: true}, {AllFormats: true, Animated: AnimatedTrue}, {AllFormats: true, Animated: AnimatedFalse},
		{Animated: AnimatedFalse}, {Theme: ThemeLight}, {Theme: ThemeAll}, {Scales: 1}, {Scales: 3},
	} {
		x = x.Canonical()
		if prev, dup := keys[x.Key()]; dup {
			t.Fatalf("%+v and %+v share key %x", prev, x, x.Key())
		}
		keys[x.Key()] = x
	}
	for _, x := range []Filter{{Animated: AnimatedTrue}, {Scales: 0xf}, {Animated: AnimatedTrue, Scales: 0xf}} {
		if !x.Canonical().IsZero() {
			t.Fatalf("%+v is the default view", x)
		}
	}
}
