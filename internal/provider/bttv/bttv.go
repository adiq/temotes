// Package bttv implements the BetterTTV emote provider.
package bttv

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

// Default endpoints.
const (
	DefaultBaseURL = "https://api.betterttv.net/3"
	DefaultCDNURL  = "https://cdn.betterttv.net"
)

// globalZeroWidth lists BTTV global emotes that clients render as overlays
// on the preceding emote. BTTV's API has no flag for this; the set mirrors
// what BTTV and Chatterino hard-code. (The API's "modifier" field marks the
// text modifiers w! h! v! z! etc. that transform the next emote; those are
// not overlays and are reported with ZeroWidth=false.)
var globalZeroWidth = map[string]bool{
	"SoSnowy": true, "IceCold": true, "SantaHat": true, "TopHat": true,
	"ReinDeer": true, "CandyCane": true, "cvMask": true, "cvHazmat": true,
}

// Provider is the BTTV provider. It is safe for concurrent use.
type Provider struct {
	c       *upstream.Client
	baseURL string
	cdnURL  string
}

var _ provider.Provider = (*Provider)(nil)

// Option configures a Provider.
type Option func(*Provider)

// WithBaseURL overrides the API base URL (default DefaultBaseURL).
func WithBaseURL(u string) Option {
	return func(p *Provider) { p.baseURL = strings.TrimRight(u, "/") }
}

// WithCDNURL overrides the image CDN base URL used in emitted image URLs.
func WithCDNURL(u string) Option {
	return func(p *Provider) { p.cdnURL = strings.TrimRight(u, "/") }
}

// New returns a BTTV provider using the shared upstream client.
func New(c *upstream.Client, opts ...Option) *Provider {
	p := &Provider{c: c, baseURL: DefaultBaseURL, cdnURL: DefaultCDNURL}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Name implements provider.Provider.
func (p *Provider) Name() emote.Provider { return emote.BTTV }

// Global implements provider.Provider.
func (p *Provider) Global(ctx context.Context) ([]emote.Emote, error) {
	var raw []wireEmote
	if err := p.get(ctx, p.baseURL+"/cached/emotes/global", &raw); err != nil {
		return nil, err
	}
	return p.normalise(raw, true), nil
}

// Channel implements provider.Provider: channel emotes followed by shared
// emotes. ch.ID must be a Twitch user id.
func (p *Provider) Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	if ch.Platform != "" && ch.Platform != emote.PlatformTwitch {
		return nil, fmt.Errorf("bttv: platform %q: %w", ch.Platform, provider.ErrNotFound)
	}
	if !isDigits(ch.ID) {
		return nil, fmt.Errorf("bttv: channel id %q: %w", ch.ID, provider.ErrNotFound)
	}
	var raw struct {
		ChannelEmotes []wireEmote `json:"channelEmotes"`
		SharedEmotes  []wireEmote `json:"sharedEmotes"`
	}
	if err := p.get(ctx, p.baseURL+"/cached/users/twitch/"+url.PathEscape(ch.ID), &raw); err != nil {
		return nil, err
	}
	all := make([]wireEmote, 0, len(raw.ChannelEmotes)+len(raw.SharedEmotes))
	all = append(all, raw.ChannelEmotes...)
	all = append(all, raw.SharedEmotes...)
	return p.normalise(all, false), nil
}

func (p *Provider) get(ctx context.Context, u string, out any) error {
	if err := p.c.GetJSON(ctx, u, out); err != nil {
		if upstream.IsStatus(err, 404) {
			return fmt.Errorf("bttv: %w: %w", provider.ErrNotFound, err)
		}
		return fmt.Errorf("bttv: %w", err)
	}
	return nil
}

type wireEmote struct {
	ID        string `json:"id"`
	Code      string `json:"code"`
	ImageType string `json:"imageType"`
	Animated  bool   `json:"animated"`
	Modifier  bool   `json:"modifier"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
}

// scales are BTTV's CDN size names, in ascending order.
var scales = []struct {
	name  string
	scale int
}{{"1x", 1}, {"2x", 2}, {"3x", 3}}

func (p *Provider) normalise(raw []wireEmote, global bool) []emote.Emote {
	out := make([]emote.Emote, 0, len(raw))
	for _, w := range raw {
		if w.ID == "" || w.Code == "" {
			continue
		}
		f := format(w)
		imgs := make([]emote.Image, 0, len(scales))
		base := p.cdnURL + "/emote/" + url.PathEscape(w.ID) + "/"
		for _, s := range scales {
			img := emote.Image{Scale: s.scale, Format: f, Animated: w.Animated, URL: base + s.name}
			if s.scale == 1 {
				// BTTV reports (optional) 1x dimensions only.
				img.Width, img.Height = w.Width, w.Height
			}
			imgs = append(imgs, img)
		}
		out = append(out, emote.Emote{
			ID:        w.ID,
			Code:      w.Code,
			Provider:  emote.BTTV,
			Animated:  w.Animated,
			ZeroWidth: global && globalZeroWidth[w.Code],
			Images:    imgs,
		})
	}
	return out
}

func format(w wireEmote) emote.Format {
	switch strings.ToLower(w.ImageType) {
	case "png":
		return emote.FormatPNG
	case "gif":
		return emote.FormatGIF
	case "webp":
		return emote.FormatWEBP
	case "avif":
		return emote.FormatAVIF
	}
	if w.Animated {
		return emote.FormatGIF
	}
	return emote.FormatPNG
}

func isDigits(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
