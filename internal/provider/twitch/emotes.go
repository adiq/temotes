package twitch

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
)

// DefaultEmoteURLTemplate is used when Helix omits "template".
const DefaultEmoteURLTemplate = "https://static-cdn.jtvnw.net/emoticons/v2/{{id}}/{{format}}/{{theme_mode}}/{{scale}}"

// Provider is the Twitch emote provider. It is safe for concurrent use.
type Provider struct {
	h *Helix
}

var _ provider.Provider = (*Provider)(nil)

// NewProvider returns the Twitch emote provider.
func NewProvider(h *Helix) *Provider { return &Provider{h: h} }

// Name implements provider.Provider.
func (p *Provider) Name() emote.Provider { return emote.Twitch }

// Global implements provider.Provider (GET /chat/emotes/global).
func (p *Provider) Global(ctx context.Context) ([]emote.Emote, error) {
	var resp emotesResponse
	if err := p.h.get(ctx, "/chat/emotes/global", nil, &resp); err != nil {
		return nil, err
	}
	return resp.normalise(), nil
}

// Channel implements provider.Provider (GET /chat/emotes?broadcaster_id=).
// ch.ID must be a Twitch user id; a channel without emotes yields an empty
// list, not ErrNotFound.
func (p *Provider) Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	if ch.Platform != "" && ch.Platform != emote.PlatformTwitch {
		return nil, fmt.Errorf("twitch: platform %q: %w", ch.Platform, provider.ErrNotFound)
	}
	if !isDigits(ch.ID) {
		return nil, fmt.Errorf("twitch: channel id %q: %w", ch.ID, provider.ErrNotFound)
	}
	q := url.Values{}
	q.Set("broadcaster_id", ch.ID)
	var resp emotesResponse
	if err := p.h.get(ctx, "/chat/emotes", q, &resp); err != nil {
		return nil, err
	}
	return resp.normalise(), nil
}

type emotesResponse struct {
	Data []struct {
		ID        string   `json:"id"`
		Name      string   `json:"name"`
		Format    []string `json:"format"`
		Scale     []string `json:"scale"`
		ThemeMode []string `json:"theme_mode"`
	} `json:"data"`
	Template string `json:"template"`
}

// Helix scale strings in output order; "3.0" (112px) is reported as 4.
var scales = []struct {
	helix string
	scale int
}{{"1.0", 1}, {"2.0", 2}, {"3.0", 4}}

// Formats in documented output order (gif before png).
var formats = []struct {
	helix    string
	format   emote.Format
	animated bool
}{{"animated", emote.FormatGIF, true}, {"static", emote.FormatPNG, false}}

var themes = []struct {
	helix string
	theme emote.Theme
}{{"light", emote.ThemeLight}, {"dark", emote.ThemeDark}}

func (r *emotesResponse) normalise() []emote.Emote {
	tmpl := r.Template
	if !strings.Contains(tmpl, "{{id}}") {
		tmpl = DefaultEmoteURLTemplate
	}
	out := make([]emote.Emote, 0, len(r.Data))
	for _, d := range r.Data {
		if d.ID == "" || d.Name == "" {
			continue
		}
		var imgs []emote.Image
		for _, s := range scales {
			if !slices.Contains(d.Scale, s.helix) {
				continue
			}
			for _, f := range formats {
				if !slices.Contains(d.Format, f.helix) {
					continue
				}
				for _, th := range themes {
					if !slices.Contains(d.ThemeMode, th.helix) {
						continue
					}
					imgs = append(imgs, emote.Image{
						Scale:    s.scale,
						Format:   f.format,
						Animated: f.animated,
						Theme:    th.theme,
						URL:      expand(tmpl, d.ID, f.helix, th.helix, s.helix),
					})
				}
			}
		}
		out = append(out, emote.Emote{
			ID:       d.ID,
			Code:     d.Name,
			Provider: emote.Twitch,
			Animated: slices.Contains(d.Format, "animated"),
			Images:   imgs,
		})
	}
	return out
}

func expand(tmpl, id, format, theme, scale string) string {
	return strings.NewReplacer(
		"{{id}}", url.PathEscape(id),
		"{{format}}", format,
		"{{theme_mode}}", theme,
		"{{scale}}", scale,
	).Replace(tmpl)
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
