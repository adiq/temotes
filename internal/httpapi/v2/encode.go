package v2

import (
	"strconv"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apiutil"
	"github.com/adiq/temotes/internal/service"
)

// EncoderName is the name of the v2 fragment encoder.
const EncoderName = "v2"

// Encoder returns the v2 fragment encoder to register with the service.
func Encoder() service.Encoder { return service.Encoder{Name: EncoderName, Encode: Encode} }

// Encode renders emotes as v2 JSON array elements. Each element is exactly
// what encoding/json produces for emote.Emote (HTML escaping on), except
// that an emote without images has "images":[] rather than null.
func Encode(emotes []emote.Emote) []byte {
	n := 0
	for i := range emotes {
		n += 128 + len(emotes[i].Images)*160
	}
	b := make([]byte, 0, n)
	for i := range emotes {
		if i > 0 {
			b = append(b, ',')
		}
		b = AppendEmote(b, &emotes[i])
	}
	return b
}

// AppendEmote appends one emote object.
func AppendEmote(b []byte, e *emote.Emote) []byte {
	b = append(b, `{"id":`...)
	b = apiutil.AppendString(b, e.ID)
	b = append(b, `,"code":`...)
	b = apiutil.AppendString(b, e.Code)
	b = append(b, `,"provider":`...)
	b = apiutil.AppendString(b, string(e.Provider))
	b = append(b, `,"animated":`...)
	b = strconv.AppendBool(b, e.Animated)
	b = append(b, `,"zero_width":`...)
	b = strconv.AppendBool(b, e.ZeroWidth)
	b = append(b, `,"images":[`...)
	for j := range e.Images {
		if j > 0 {
			b = append(b, ',')
		}
		b = appendImage(b, &e.Images[j])
	}
	return append(b, "]}"...)
}

func appendImage(b []byte, im *emote.Image) []byte {
	b = append(b, `{"scale":`...)
	b = strconv.AppendInt(b, int64(im.Scale), 10)
	b = append(b, `,"format":`...)
	b = apiutil.AppendString(b, string(im.Format))
	b = append(b, `,"animated":`...)
	b = strconv.AppendBool(b, im.Animated)
	if im.Theme != "" {
		b = append(b, `,"theme":`...)
		b = apiutil.AppendString(b, string(im.Theme))
	}
	b = append(b, `,"url":`...)
	b = apiutil.AppendString(b, im.URL)
	if im.Width != 0 {
		b = append(b, `,"width":`...)
		b = strconv.AppendInt(b, int64(im.Width), 10)
	}
	if im.Height != 0 {
		b = append(b, `,"height":`...)
		b = strconv.AppendInt(b, int64(im.Height), 10)
	}
	return append(b, '}')
}

// AppendChannel appends the v2 channel object.
func AppendChannel(b []byte, u *service.User) []byte {
	b = append(b, `{"id":`...)
	b = apiutil.AppendString(b, u.ID)
	b = append(b, `,"login":`...)
	b = apiutil.AppendString(b, u.Login)
	b = append(b, `,"display_name":`...)
	b = apiutil.AppendString(b, u.DisplayName)
	b = append(b, `,"avatar":`...)
	b = apiutil.AppendString(b, u.Avatar)
	b = append(b, `,"platform":`...)
	p := u.Platform
	if p == "" {
		p = emote.PlatformTwitch
	}
	b = apiutil.AppendString(b, string(p))
	return append(b, '}')
}

// ---- filters ----------------------------------------------------------------

// formats in canonical order (bit i of Filter.Formats).
var formats = [...]emote.Format{emote.FormatWEBP, emote.FormatAVIF, emote.FormatGIF, emote.FormatPNG}

func formatBit(f emote.Format) uint8 {
	for i, x := range formats {
		if x == f {
			return 1 << i
		}
	}
	return 0
}

// Animated filter modes.
const (
	AnimatedAny    uint8 = iota // no filter
	AnimatedPrefer              // animated=true: animated renditions where the emote has them
	AnimatedStatic              // animated=false: static renditions only
)

// Filter is the canonical form of the list query filters. The zero value
// filters nothing.
type Filter struct {
	Formats  uint8       // bitmask over formats; 0 = all
	Theme    emote.Theme // "" = all
	Animated uint8       // AnimatedAny, AnimatedPrefer or AnimatedStatic
	Scales   uint8       // bit s-1 for scale s; 0 = all
}

// IsZero reports whether f filters nothing.
func (f Filter) IsZero() bool { return f == Filter{} }

// Key is f's canonical encoding for the assembled-response cache key
// (0 for no filter).
func (f Filter) Key() uint64 {
	if f.IsZero() {
		return 0
	}
	var th uint64
	switch f.Theme {
	case emote.ThemeLight:
		th = 1
	case emote.ThemeDark:
		th = 2
	}
	return 1<<63 | uint64(f.Formats) | th<<8 | uint64(f.Animated)<<16 | uint64(f.Scales)<<24
}

// Apply returns the emotes with f applied: images not matching are dropped,
// and so are emotes left without images. The input is not modified.
func (f Filter) Apply(in []emote.Emote) []emote.Emote {
	out := make([]emote.Emote, 0, len(in))
	for i := range in {
		if e, ok := f.apply(&in[i]); ok {
			out = append(out, e)
		}
	}
	return out
}

func (f Filter) apply(e *emote.Emote) (emote.Emote, bool) {
	imgs := make([]emote.Image, 0, len(e.Images))
	anyAnimated := false
	for _, im := range e.Images {
		switch {
		case f.Formats != 0 && f.Formats&formatBit(im.Format) == 0:
		case f.Theme != "" && im.Theme != "" && im.Theme != f.Theme:
		case f.Scales != 0 && (im.Scale < 1 || im.Scale > 8 || f.Scales&(1<<(im.Scale-1)) == 0):
		case f.Animated == AnimatedStatic && im.Animated:
		default:
			imgs = append(imgs, im)
			anyAnimated = anyAnimated || im.Animated
		}
	}
	if f.Animated == AnimatedPrefer && anyAnimated {
		k := 0
		for _, im := range imgs {
			if im.Animated {
				imgs[k] = im
				k++
			}
		}
		imgs = imgs[:k]
	}
	if len(imgs) == 0 {
		return emote.Emote{}, false
	}
	out := *e
	out.Images = imgs
	return out, true
}

// ---- image selection ------------------------------------------------------------

// ImagePref describes the rendition the image route looks for.
type ImagePref struct {
	Scale    int          // 0 = largest
	Format   emote.Format // "" = webp, avif, gif, png in that order
	Theme    emote.Theme  // preferred Twitch theme
	Animated bool         // true: animated if available; false: static only
}

// formatRank orders formats by default preference.
func formatRank(f emote.Format) int {
	for i, x := range formats {
		if x == f {
			return i
		}
	}
	return len(formats)
}

// SelectImage returns the best rendition of e for p, or false when none
// satisfies the hard constraints (explicit scale, explicit format, static).
// Ranking: matching theme, then animated (when wanted), then scale
// (largest unless given), then format preference.
func SelectImage(e *emote.Emote, p ImagePref) (*emote.Image, bool) {
	var best *emote.Image
	var bestScore [4]int
	for i := range e.Images {
		im := &e.Images[i]
		if p.Scale != 0 && im.Scale != p.Scale {
			continue
		}
		if p.Format != "" && im.Format != p.Format {
			continue
		}
		if !p.Animated && im.Animated {
			continue
		}
		var sc [4]int
		if im.Theme == "" || im.Theme == p.Theme {
			sc[0] = 1
		}
		if p.Animated && im.Animated {
			sc[1] = 1
		}
		sc[2] = im.Scale
		sc[3] = -formatRank(im.Format)
		if best == nil || greater(sc, bestScore) {
			best, bestScore = im, sc
		}
	}
	return best, best != nil
}

func greater(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}
