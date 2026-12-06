package v1

import (
	"strconv"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi/apiutil"
	"github.com/adiq/temotes/internal/service"
)

// EncoderName is the name of the v1 fragment encoder.
const EncoderName = "v1"

// Encoder returns the v1 fragment encoder to register with the service.
func Encoder() service.Encoder { return service.Encoder{Name: EncoderName, Encode: Encode} }

// providerInt is the v1 wire value of each provider.
func providerInt(p emote.Provider) (byte, bool) {
	switch p {
	case emote.Twitch:
		return '0', true
	case emote.SevenTV:
		return '1', true
	case emote.BTTV:
		return '2', true
	case emote.FFZ:
		return '3', true
	}
	return 0, false
}

// Encode renders emotes as v1 JSON array elements, byte-compatible with the
// v1 service (Fiber + encoding/json):
//
//	{"provider":1,"code":"…","urls":[{"size":"1x","url":"…"},…]}
//
// Emotes of providers unknown to v1 are skipped.
func Encode(emotes []emote.Emote) []byte {
	b := make([]byte, 0, len(emotes)*360)
	first := true
	for i := range emotes {
		e := &emotes[i]
		pi, ok := providerInt(e.Provider)
		if !ok {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(b, `{"provider":`...)
		b = append(b, pi)
		b = append(b, `,"code":`...)
		b = apiutil.AppendString(b, e.Code)
		b = append(b, `,"urls":[`...)
		n := 0
		eachURL(e, func(label string, urlParts ...string) bool {
			if n > 0 {
				b = append(b, ',')
			}
			n++
			b = append(b, `{"size":"`...)
			b = append(b, label...)
			b = append(b, `","url":`...)
			b = appendStringParts(b, urlParts...)
			b = append(b, '}')
			return true
		})
		b = append(b, "]}"...)
	}
	return b
}

// appendStringParts appends the concatenation of parts as one JSON string.
func appendStringParts(b []byte, parts ...string) []byte {
	b = append(b, '"')
	for _, p := range parts {
		b = apiutil.AppendStringContent(b, p)
	}
	return append(b, '"')
}

// Size labels by v1 scale.
var labels = [...]string{"", "1x", "2x", "3x", "4x"}

const (
	twitchCDN = "https://static-cdn.jtvnw.net/emoticons/v2/"
	sevenCDN  = "https://cdn.7tv.app/emote/"
	bttvCDN   = "https://cdn.betterttv.net/emote/"
)

// twitchScale maps a domain scale to the Helix scale string. Domain scale 4
// is Twitch's "3.0" (labelled 4x in v1).
func twitchScale(s int) string {
	switch s {
	case 1:
		return "1.0"
	case 2:
		return "2.0"
	case 4:
		return "3.0"
	}
	return ""
}

// twitchTheme is the v1 theme: light when the emote has it, else its first
// theme.
func twitchTheme(e *emote.Emote) string {
	first := ""
	for i := range e.Images {
		th := e.Images[i].Theme
		if th == emote.ThemeLight {
			return string(emote.ThemeLight)
		}
		if first == "" {
			first = string(th)
		}
	}
	if first == "" {
		return string(emote.ThemeLight)
	}
	return first
}

// eachURL calls fn(label, url parts...) for each v1 url of e, in v1 output
// order, until fn returns false. The url is the concatenation of the parts
// (so the encoder never builds intermediate strings).
func eachURL(e *emote.Emote, fn func(label string, urlParts ...string) bool) {
	switch e.Provider {
	case emote.Twitch:
		theme := twitchTheme(e)
		var seen [5]bool
		for s := 1; s <= 4; s++ {
			for i := range e.Images {
				if e.Images[i].Scale == s {
					seen[s] = true
					break
				}
			}
		}
		for s := 1; s <= 4; s++ {
			hs := twitchScale(s)
			if !seen[s] || hs == "" {
				continue
			}
			if !fn(labels[s], twitchCDN, e.ID, "/default/", theme, "/", hs) {
				return
			}
		}
	case emote.SevenTV:
		for s := 1; s <= 4; s++ {
			if !fn(labels[s], sevenCDN, e.ID, "/", labels[s], ".webp") {
				return
			}
		}
	case emote.BTTV:
		for s := 1; s <= 3; s++ {
			if !fn(labels[s], bttvCDN, e.ID, "/", labels[s]) {
				return
			}
		}
	case emote.FFZ:
		last := 0
		for i := range e.Images {
			im := &e.Images[i]
			if im.Animated || im.Scale <= last || im.Scale > 4 {
				continue
			}
			last = im.Scale
			if !fn(labels[im.Scale], im.URL) {
				return
			}
		}
	}
}

// URLFor returns e's v1 url for size ("1x".."4x").
func URLFor(e *emote.Emote, size string) (string, bool) {
	var out string
	found := false
	eachURL(e, func(label string, parts ...string) bool {
		if label != size {
			return true
		}
		out, found = concat(parts), true
		return false
	})
	return out, found
}

// LargestURL returns e's v1 url of the largest available size.
func LargestURL(e *emote.Emote) (string, bool) {
	var best []string
	bestLabel := ""
	eachURL(e, func(label string, parts ...string) bool {
		if label > bestLabel { // "1x" < "2x" < "3x" < "4x"
			bestLabel = label
			best = append(best[:0], parts...)
		}
		return true
	})
	if bestLabel == "" {
		return "", false
	}
	return concat(best), true
}

func concat(parts []string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	b := make([]byte, 0, n)
	for _, p := range parts {
		b = append(b, p...)
	}
	return string(b)
}

// appendID appends the v1 /id body.
func appendID(b []byte, id int64, u service.User) []byte {
	b = append(b, `{"id":`...)
	b = strconv.AppendInt(b, id, 10)
	b = append(b, `,"login":`...)
	b = apiutil.AppendString(b, u.Login)
	b = append(b, `,"display_name":`...)
	b = apiutil.AppendString(b, u.DisplayName)
	b = append(b, `,"avatar":`...)
	b = apiutil.AppendString(b, u.Avatar)
	return append(b, '}')
}
