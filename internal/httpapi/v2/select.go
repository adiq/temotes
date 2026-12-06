package v2

import (
	"github.com/adiq/temotes/internal/emote"
)

// Image selection of the list routes (Filter) and the image redirect routes
// (SelectImage). Both share one rule set:
//
//   - Animation: the animated rendition when the emote has one, unless
//     static renditions are asked for (animated=false, a hard filter).
//   - Format: one format per emote. The first format of an ordered
//     preference list the emote has; without a preference (or when the
//     emote has none of the preferred formats) the provider default: the
//     format of the first image, in the documented domain order, that has
//     the wanted animation state. Within the chosen format the wanted
//     animation state is used when that format has it, else whatever the
//     format has.
//   - Theme (Twitch only): dark unless light (or both) is asked for; an
//     emote without the wanted theme keeps the theme it has.
//   - Scales: a hard filter; every scale by default.

// formats in canonical order; a format's code is its index + 1.
var formats = [...]emote.Format{emote.FormatWEBP, emote.FormatAVIF, emote.FormatGIF, emote.FormatPNG}

func formatCode(f emote.Format) uint16 {
	for i, x := range formats {
		if x == f {
			return uint16(i + 1)
		}
	}
	return 0
}

// Animated modes of a Filter.
const (
	AnimatedDefault uint8 = iota // unset: animated where available; with all formats, both states
	AnimatedTrue                 // animated=true: animated renditions where the emote has them
	AnimatedFalse                // animated=false: static renditions only
)

// Theme modes of a Filter.
const (
	ThemeDark  uint8 = iota // default
	ThemeLight              // theme=light
	ThemeAll                // theme=all
)

// maxPrefs is the length of a format preference list (no duplicates).
const maxPrefs = len(formats)

// Filter is the canonical form of the list query parameters. The zero value
// is the default view (one format per emote, dark Twitch images, every
// scale) and is what the pre-encoded fragments hold.
type Filter struct {
	// Prefs is the ordered format preference: 3-bit format codes, first
	// preference in the lowest bits, 0-terminated. 0 = provider default.
	Prefs uint16
	// AllFormats returns every format (formats=all).
	AllFormats bool
	Theme      uint8 // ThemeDark, ThemeLight or ThemeAll
	Animated   uint8 // AnimatedDefault, AnimatedTrue or AnimatedFalse
	Scales     uint8 // bit s-1 for scale s; 0 = all
}

// AddPref appends f to the preference list. It reports false for an unknown
// format, a duplicate, or a full list.
func (f *Filter) AddPref(x emote.Format) bool {
	c := formatCode(x)
	if c == 0 {
		return false
	}
	for i := range maxPrefs {
		switch cur := f.Prefs >> (3 * i) & 7; cur {
		case c:
			return false
		case 0:
			f.Prefs |= c << (3 * i)
			return true
		}
	}
	return false
}

// prefs returns the preference list.
func (f Filter) prefs() (out [maxPrefs]emote.Format, n int) {
	for i := range maxPrefs {
		c := f.Prefs >> (3 * i) & 7
		if c == 0 || int(c) > len(formats) {
			break
		}
		out[n] = formats[c-1]
		n++
	}
	return out, n
}

// Canonical folds explicit defaults into the zero value so that equivalent
// queries share one cache entry: animated=true without formats=all is the
// default, and so is every scale listed.
func (f Filter) Canonical() Filter {
	if f.AllFormats {
		f.Prefs = 0
	} else if f.Animated == AnimatedTrue {
		f.Animated = AnimatedDefault
	}
	if f.Scales&0xf == 0xf {
		f.Scales = 0
	}
	return f
}

// IsZero reports whether f is the default view.
func (f Filter) IsZero() bool { return f == Filter{} }

// Key is f's encoding for the assembled-response cache key (0 for the
// default view). f must be canonical.
func (f Filter) Key() uint64 {
	if f.IsZero() {
		return 0
	}
	var all uint64
	if f.AllFormats {
		all = 1
	}
	return 1<<63 | uint64(f.Prefs) | all<<15 | uint64(f.Theme)<<16 | uint64(f.Animated)<<24 | uint64(f.Scales)<<32
}

// Apply returns the emotes with f's image selection applied. An emote that
// has images but none matching (only possible with scales or
// animated=false) is dropped; emotes without any image are kept as they
// are. The input is not modified.
func (f Filter) Apply(in []emote.Emote) []emote.Emote {
	out := make([]emote.Emote, 0, len(in))
	for i := range in {
		e := in[i]
		if len(e.Images) > 0 {
			e.Images = f.Select(&in[i], nil)
			if len(e.Images) == 0 {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// Select appends e's images selected by f to dst, in domain order.
func (f Filter) Select(e *emote.Emote, dst []emote.Image) []emote.Image {
	start := len(dst)
	// Hard filters: scales and animated=false.
	anim := false
	for _, im := range e.Images {
		if f.Scales != 0 && (im.Scale < 1 || im.Scale > 8 || f.Scales&(1<<(im.Scale-1)) == 0) {
			continue
		}
		if f.Animated == AnimatedFalse && im.Animated {
			continue
		}
		dst = append(dst, im)
		anim = anim || im.Animated
	}
	c := dst[start:]
	c = keepTheme(c, f.Theme)
	switch {
	case !f.AllFormats:
		c = keepFormat(c, f, anim)
	case f.Animated == AnimatedTrue && anim:
		c = keep(c, func(im *emote.Image) bool { return im.Animated })
	}
	return dst[:start+len(c)]
}

// keepTheme keeps the Twitch images of the wanted theme, or every image
// when the emote has none of that theme.
func keepTheme(c []emote.Image, mode uint8) []emote.Image {
	if mode == ThemeAll {
		return c
	}
	want := emote.ThemeDark
	if mode == ThemeLight {
		want = emote.ThemeLight
	}
	has := false
	for i := range c {
		if c[i].Theme == want {
			has = true
			break
		}
	}
	if !has {
		return c
	}
	return keep(c, func(im *emote.Image) bool { return im.Theme == "" || im.Theme == want })
}

// keepFormat keeps the images of the one format f picks for the emote
// (anim: whether any candidate is animated, i.e. the wanted state).
func keepFormat(c []emote.Image, f Filter, anim bool) []emote.Image {
	if len(c) == 0 {
		return c
	}
	format := DefaultFormat(c, anim)
	prefs, n := f.prefs()
pick:
	for _, p := range prefs[:n] {
		for i := range c {
			if c[i].Format == p {
				format = p
				break pick
			}
		}
	}
	state := false
	for i := range c {
		if c[i].Format == format && c[i].Animated == anim {
			state = true
			break
		}
	}
	return keep(c, func(im *emote.Image) bool {
		return im.Format == format && (!state || im.Animated == anim)
	})
}

// DefaultFormat is the provider default format among images: the format of
// the first image (in domain order) whose animation state is animated,
// else of the first image. images must not be empty.
func DefaultFormat(images []emote.Image, animated bool) emote.Format {
	for i := range images {
		if images[i].Animated == animated {
			return images[i].Format
		}
	}
	return images[0].Format
}

// keep filters c in place.
func keep(c []emote.Image, ok func(*emote.Image) bool) []emote.Image {
	k := 0
	for i := range c {
		if ok(&c[i]) {
			c[k] = c[i]
			k++
		}
	}
	return c[:k]
}

// ---- image redirect ------------------------------------------------------------

// ImagePref describes the rendition the image route looks for.
type ImagePref struct {
	Scale    int          // 0 = largest
	Format   emote.Format // "" = provider default; else required
	Theme    emote.Theme  // preferred Twitch theme ("" = dark)
	Animated bool         // true: animated if available; false: static only
}

// SelectImage returns the rendition of e for p, or false when none satisfies
// the hard constraints (explicit scale, explicit format, static). It applies
// the list routes' selection (see Filter) and returns the largest remaining
// scale.
func SelectImage(e *emote.Emote, p ImagePref) (*emote.Image, bool) {
	var f Filter
	if p.Scale >= 1 && p.Scale <= 8 {
		f.Scales = 1 << (p.Scale - 1)
	} else if p.Scale != 0 {
		return nil, false
	}
	if p.Format != "" && !f.AddPref(p.Format) {
		return nil, false
	}
	if p.Theme == emote.ThemeLight {
		f.Theme = ThemeLight
	}
	if !p.Animated {
		f.Animated = AnimatedFalse
	}
	var buf [8]emote.Image
	imgs := f.Select(e, buf[:0])
	var best *emote.Image
	for i := range imgs {
		im := &imgs[i]
		if p.Format != "" && im.Format != p.Format {
			return nil, false // the preference fell back: no such format
		}
		if best == nil || im.Scale > best.Scale {
			best = im
		}
	}
	if best == nil {
		return nil, false
	}
	out := *best
	return &out, true
}
