// Package emote holds the provider-independent domain model. Every provider
// normalises its upstream payload into these types exactly once, at fetch
// time; API versions only ever encode them.
package emote

// Provider identifies an emote source. The string value is the public name
// used in URLs ("/emotes/7tv.bttv") and in the v2 payload.
type Provider string

const (
	Twitch  Provider = "twitch"
	SevenTV Provider = "7tv"
	BTTV    Provider = "bttv"
	FFZ     Provider = "ffz"
)

// Platform identifies the streaming platform a channel lives on. Only Twitch
// is implemented; the type exists so Kick/YouTube can be added without
// reshaping the model.
type Platform string

const PlatformTwitch Platform = "twitch"

// ChannelRef addresses a channel by its stable platform id (never a login).
type ChannelRef struct {
	Platform Platform
	ID       string
}

// Format is an image container format.
type Format string

const (
	FormatWEBP Format = "webp"
	FormatAVIF Format = "avif"
	FormatGIF  Format = "gif"
	FormatPNG  Format = "png"
)

// Theme is the background an image variant is designed for. Empty means the
// image is theme-independent (every provider except Twitch).
type Theme string

const (
	ThemeNone  Theme = ""
	ThemeLight Theme = "light"
	ThemeDark  Theme = "dark"
)

// Image is one concrete, directly fetchable rendition of an emote.
type Image struct {
	// Scale is the nominal size multiplier: 1, 2, 3 or 4. Twitch's "3.0"
	// scale is 112px and is reported as 4.
	Scale    int    `json:"scale"`
	Format   Format `json:"format"`
	Animated bool   `json:"animated"`
	Theme    Theme  `json:"theme,omitempty"`
	URL      string `json:"url"`
	// Width and Height are in pixels; 0 when the provider does not say.
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
}

// Emote is a single normalised emote.
type Emote struct {
	// ID is the provider's own identifier, always as a string.
	ID string `json:"id"`
	// Code is the text that triggers the emote in chat (for 7TV: the alias
	// in the set, not the emote's default name).
	Code      string   `json:"code"`
	Provider  Provider `json:"provider"`
	Animated  bool     `json:"animated"`
	ZeroWidth bool     `json:"zero_width"`
	// Images lists every rendition, ordered by scale ascending, then by
	// format in the order webp, avif, gif, png, static before animated.
	Images []Image `json:"images"`
}
