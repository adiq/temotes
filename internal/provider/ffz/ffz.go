// Package ffz implements the FrankerFaceZ emote provider.
package ffz

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

// DefaultBaseURL is the FFZ v1 API.
const DefaultBaseURL = "https://api.frankerfacez.com/v1"

// modifierHidden is FFZ's "Hidden" modifier flag: the modifier emote itself
// is not drawn, it only applies an effect (ffzHyper, ffzW, ...).
const modifierHidden = 1

// Provider is the FFZ provider. It is safe for concurrent use.
type Provider struct {
	c       *upstream.Client
	baseURL string
}

var _ provider.Provider = (*Provider)(nil)

// Option configures a Provider.
type Option func(*Provider)

// WithBaseURL overrides the API base URL (default DefaultBaseURL).
func WithBaseURL(u string) Option {
	return func(p *Provider) { p.baseURL = strings.TrimRight(u, "/") }
}

// New returns an FFZ provider using the shared upstream client.
func New(c *upstream.Client, opts ...Option) *Provider {
	p := &Provider{c: c, baseURL: DefaultBaseURL}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Name implements provider.Provider.
func (p *Provider) Name() emote.Provider { return emote.FFZ }

// Global implements provider.Provider. Only the sets listed in default_sets
// are returned, in that order; the payload also carries per-user sets
// (e.g. supporter emote effects) that are not global for everyone.
func (p *Provider) Global(ctx context.Context) ([]emote.Emote, error) {
	var raw struct {
		DefaultSets []int64            `json:"default_sets"`
		Sets        map[string]wireSet `json:"sets"`
	}
	if err := p.get(ctx, p.baseURL+"/set/global", &raw); err != nil {
		return nil, err
	}
	out := []emote.Emote{}
	for _, id := range raw.DefaultSets {
		set, ok := raw.Sets[strconv.FormatInt(id, 10)]
		if !ok {
			continue
		}
		out = appendSet(out, set)
	}
	return out, nil
}

// Channel implements provider.Provider. ch.ID must be a Twitch user id.
func (p *Provider) Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	if ch.Platform != "" && ch.Platform != emote.PlatformTwitch {
		return nil, fmt.Errorf("ffz: platform %q: %w", ch.Platform, provider.ErrNotFound)
	}
	if !isDigits(ch.ID) {
		return nil, fmt.Errorf("ffz: channel id %q: %w", ch.ID, provider.ErrNotFound)
	}
	var raw struct {
		Room *struct {
			Set int64 `json:"set"`
		} `json:"room"`
		Sets map[string]wireSet `json:"sets"`
	}
	if err := p.get(ctx, p.baseURL+"/room/id/"+url.PathEscape(ch.ID), &raw); err != nil {
		return nil, err
	}
	if raw.Room == nil {
		return nil, fmt.Errorf("ffz: room %s missing from response: %w", ch.ID, provider.ErrNotFound)
	}
	out := []emote.Emote{}
	if set, ok := raw.Sets[strconv.FormatInt(raw.Room.Set, 10)]; ok {
		out = appendSet(out, set)
	}
	return out, nil
}

func (p *Provider) get(ctx context.Context, u string, out any) error {
	if err := p.c.GetJSON(ctx, u, out); err != nil {
		if upstream.IsStatus(err, 404) {
			return fmt.Errorf("ffz: %w: %w", provider.ErrNotFound, err)
		}
		return fmt.Errorf("ffz: %w", err)
	}
	return nil
}

type wireSet struct {
	ID        int64       `json:"id"`
	Emoticons []wireEmote `json:"emoticons"`
}

type wireEmote struct {
	ID            int64             `json:"id"`
	Name          string            `json:"name"`
	Width         int               `json:"width"`
	Height        int               `json:"height"`
	Modifier      bool              `json:"modifier"`
	ModifierFlags int64             `json:"modifier_flags"`
	URLs          map[string]string `json:"urls"`
	Animated      map[string]string `json:"animated"`
}

func appendSet(out []emote.Emote, set wireSet) []emote.Emote {
	for _, w := range set.Emoticons {
		if w.ID == 0 || w.Name == "" {
			continue
		}
		out = append(out, normalise(w))
	}
	return out
}

func normalise(w wireEmote) emote.Emote {
	static := sortedURLs(w.URLs)
	animated := sortedURLs(w.Animated)
	imgs := make([]emote.Image, 0, len(static)+len(animated))
	// Merge by scale; within a scale webp (animated) precedes png (static)
	// per the documented format order.
	i, j := 0, 0
	for i < len(static) || j < len(animated) {
		if j < len(animated) && (i >= len(static) || animated[j].scale <= static[i].scale) {
			imgs = append(imgs, image(w, animated[j], emote.FormatWEBP, true))
			j++
		} else {
			imgs = append(imgs, image(w, static[i], emote.FormatPNG, false))
			i++
		}
	}
	return emote.Emote{
		ID:        strconv.FormatInt(w.ID, 10),
		Code:      w.Name,
		Provider:  emote.FFZ,
		Animated:  len(animated) > 0,
		ZeroWidth: w.Modifier && w.ModifierFlags&modifierHidden == 0,
		Images:    imgs,
	}
}

func image(w wireEmote, u scaledURL, f emote.Format, animated bool) emote.Image {
	return emote.Image{
		Scale:    u.scale,
		Format:   f,
		Animated: animated,
		URL:      u.url,
		Width:    w.Width * u.scale,
		Height:   w.Height * u.scale,
	}
}

type scaledURL struct {
	scale int
	url   string
}

// sortedURLs turns FFZ's {"1": url, "2": url, "4": url} map into a slice
// sorted by scale, dropping unknown keys and empty URLs.
func sortedURLs(m map[string]string) []scaledURL {
	out := make([]scaledURL, 0, len(m))
	for k, v := range m {
		s, err := strconv.Atoi(k)
		if err != nil || s < 1 || s > 4 || v == "" {
			continue
		}
		if strings.HasPrefix(v, "//") {
			v = "https:" + v
		}
		out = append(out, scaledURL{s, v})
	}
	slices.SortFunc(out, func(a, b scaledURL) int { return cmp.Compare(a.scale, b.scale) })
	return out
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
