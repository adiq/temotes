package v2

import (
	"strconv"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apiutil"
	"github.com/adiq/temotes/internal/service"
)

// EncoderName is the name of the v2 fragment encoder.
const EncoderName = "v2"

// Encoder returns the v2 fragment encoder to register with the service. Its
// fragments are the default (unfiltered) list view: every emote, with the
// images the zero Filter selects.
func Encoder() service.Encoder { return service.Encoder{Name: EncoderName, Encode: EncodeDefault} }

// EncodeDefault renders emotes as v2 JSON array elements with the default
// image selection (Filter{}). It never drops an emote, so a set's emote
// count is also the count of the encoded elements.
func EncodeDefault(emotes []emote.Emote) []byte {
	return Encode(Filter{}.Apply(emotes))
}

// Encode renders emotes as v2 JSON array elements with every image they
// carry. Each element is what encoding/json produces for the documented
// Emote type (HTML escaping on, false booleans omitted), except that an
// emote without images has "images":[] rather than null.
func Encode(emotes []emote.Emote) []byte {
	n := 0
	for i := range emotes {
		n += 112 + len(emotes[i].Images)*144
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
	if e.Animated {
		b = append(b, `,"animated":true`...)
	}
	if e.ZeroWidth {
		b = append(b, `,"zero_width":true`...)
	}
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
	if im.Animated {
		b = append(b, `,"animated":true`...)
	}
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
