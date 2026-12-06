// Package seventv implements the 7TV emote provider on top of the public,
// unauthenticated v4 GraphQL API.
package seventv

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

// DefaultEndpoint is the 7TV v4 GraphQL endpoint.
const DefaultEndpoint = "https://7tv.io/v4/gql"

// maxPages bounds the pagination fallback (see fetchPages).
const (
	maxPages = 50
	perPage  = 250
)

// itemFields selects everything the normaliser needs from an emote set item.
const itemFields = `id alias flags{zeroWidth} emote{id defaultName flags{animated defaultZeroWidth} images{url mime scale width height frameCount size}}`

// Both queries take optional $page/$perPage; when null 7TV returns the whole
// set in one page (verified live: a 953-emote set came back complete).
const (
	globalQuery = `query($page:Int,$perPage:Int){emoteSets{global{id name emotes(page:$page,perPage:$perPage){totalCount pageCount items{` + itemFields + `}}}}}`

	channelQuery = `query($platform:Platform!,$id:String!,$page:Int,$perPage:Int){users{userByConnection(platform:$platform,platformId:$id){id style{activeEmoteSetId activeEmoteSet{id name emotes(page:$page,perPage:$perPage){totalCount pageCount items{` + itemFields + `}}}}}}}`
)

// Provider is the 7TV provider. It is safe for concurrent use.
type Provider struct {
	c        *upstream.Client
	endpoint string
}

var _ provider.Provider = (*Provider)(nil)

// Option configures a Provider.
type Option func(*Provider)

// WithEndpoint overrides the GraphQL endpoint URL (tests).
func WithEndpoint(u string) Option { return func(p *Provider) { p.endpoint = u } }

// New returns a 7TV provider using the shared upstream client.
func New(c *upstream.Client, opts ...Option) *Provider {
	p := &Provider{c: c, endpoint: DefaultEndpoint}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Name implements provider.Provider.
func (p *Provider) Name() emote.Provider { return emote.SevenTV }

// Global implements provider.Provider.
func (p *Provider) Global(ctx context.Context) ([]emote.Emote, error) {
	fetch := func(ctx context.Context, vars map[string]any) (*emoteList, error) {
		var resp gqlResponse[globalData]
		if err := p.query(ctx, globalQuery, vars, &resp); err != nil {
			return nil, err
		}
		if resp.Data == nil || resp.Data.EmoteSets.Global == nil {
			return nil, errors.New("seventv: global emote set missing from response")
		}
		return &resp.Data.EmoteSets.Global.Emotes, nil
	}
	return p.collect(ctx, map[string]any{}, fetch)
}

// connections maps a channel's platform to 7TV's connection platform.
var connections = map[emote.Platform]string{
	"":                   "TWITCH",
	emote.PlatformTwitch: "TWITCH",
	emote.PlatformKick:   "KICK",
}

// Channel implements provider.Provider. ch.ID must be the numeric user id
// on its platform: Twitch, or Kick (the user_id, which is what 7TV stores
// for KICK connections).
func (p *Provider) Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	platform, ok := connections[ch.Platform]
	if !ok {
		return nil, fmt.Errorf("seventv: platform %q: %w", ch.Platform, provider.ErrNotFound)
	}
	if !isDigits(ch.ID) {
		return nil, fmt.Errorf("seventv: channel id %q: %w", ch.ID, provider.ErrNotFound)
	}
	fetch := func(ctx context.Context, vars map[string]any) (*emoteList, error) {
		var resp gqlResponse[channelData]
		if err := p.query(ctx, channelQuery, vars, &resp); err != nil {
			return nil, err
		}
		if resp.Data == nil {
			return nil, errors.New("seventv: empty data in response")
		}
		u := resp.Data.Users.UserByConnection
		if u == nil || u.Style.ActiveEmoteSet == nil {
			return nil, fmt.Errorf("seventv: channel %s: %w", ch.ID, provider.ErrNotFound)
		}
		return &u.Style.ActiveEmoteSet.Emotes, nil
	}
	return p.collect(ctx, map[string]any{"platform": platform, "id": ch.ID}, fetch)
}

type fetchFunc func(ctx context.Context, vars map[string]any) (*emoteList, error)

// collect fetches the set unpaginated and, should 7TV ever start truncating
// (totalCount > len(items)), re-reads it page by page.
func (p *Provider) collect(ctx context.Context, vars map[string]any, fetch fetchFunc) ([]emote.Emote, error) {
	list, err := fetch(ctx, vars)
	if err != nil {
		return nil, err
	}
	items := list.Items
	if list.TotalCount > len(items) {
		paged, err := p.fetchPages(ctx, vars, fetch)
		if err != nil {
			return nil, err
		}
		if len(paged) > len(items) {
			items = paged
		}
	}
	out := make([]emote.Emote, 0, len(items))
	for _, it := range items {
		if e, ok := normalise(it); ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// fetchPages walks pages 1..pageCount. Live, 7TV pages are not always full
// (page 2 of a 100-per-page walk returned 99), so items are de-duplicated by
// set-item id and the walk runs to pageCount rather than stopping early.
func (p *Provider) fetchPages(ctx context.Context, base map[string]any, fetch fetchFunc) ([]item, error) {
	var all []item
	seen := map[string]bool{}
	for page := 1; page <= maxPages; page++ {
		vars := make(map[string]any, len(base)+2)
		for k, v := range base {
			vars[k] = v
		}
		vars["page"], vars["perPage"] = page, perPage
		list, err := fetch(ctx, vars)
		if err != nil {
			return nil, err
		}
		for _, it := range list.Items {
			key := it.ID + "\x00" + it.Alias
			if !seen[key] {
				seen[key] = true
				all = append(all, it)
			}
		}
		if page >= list.PageCount || len(list.Items) == 0 {
			break
		}
	}
	return all, nil
}

func (p *Provider) query(ctx context.Context, q string, vars map[string]any, out interface{ gqlErr() error }) error {
	body := map[string]any{"query": q, "variables": vars}
	// GraphQL queries are read-only, so the POST is safe to retry.
	if err := p.c.PostJSON(ctx, p.endpoint, body, out, upstream.Idempotent()); err != nil {
		if upstream.IsStatus(err, 404) {
			return fmt.Errorf("seventv: %w: %w", provider.ErrNotFound, err)
		}
		return fmt.Errorf("seventv: %w", err)
	}
	return out.gqlErr()
}

// ---- wire types ----

type gqlError struct {
	Message string `json:"message"`
}

type gqlResponse[T any] struct {
	Data   *T         `json:"data"`
	Errors []gqlError `json:"errors"`
}

func (r *gqlResponse[T]) gqlErr() error {
	if len(r.Errors) == 0 {
		return nil
	}
	msgs := make([]string, 0, len(r.Errors))
	for _, e := range r.Errors {
		msgs = append(msgs, e.Message)
	}
	return fmt.Errorf("seventv: graphql: %s", strings.Join(msgs, "; "))
}

type emoteList struct {
	TotalCount int    `json:"totalCount"`
	PageCount  int    `json:"pageCount"`
	Items      []item `json:"items"`
}

type emoteSet struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Emotes emoteList `json:"emotes"`
}

type globalData struct {
	EmoteSets struct {
		Global *emoteSet `json:"global"`
	} `json:"emoteSets"`
}

type channelData struct {
	Users struct {
		UserByConnection *struct {
			ID    string `json:"id"`
			Style struct {
				ActiveEmoteSetID *string   `json:"activeEmoteSetId"`
				ActiveEmoteSet   *emoteSet `json:"activeEmoteSet"`
			} `json:"style"`
		} `json:"userByConnection"`
	} `json:"users"`
}

type item struct {
	ID    string `json:"id"`
	Alias string `json:"alias"`
	Flags struct {
		ZeroWidth bool `json:"zeroWidth"`
	} `json:"flags"`
	Emote *struct {
		ID          string `json:"id"`
		DefaultName string `json:"defaultName"`
		Flags       struct {
			Animated         bool `json:"animated"`
			DefaultZeroWidth bool `json:"defaultZeroWidth"`
		} `json:"flags"`
		Images []image `json:"images"`
	} `json:"emote"`
}

type image struct {
	URL        string `json:"url"`
	Mime       string `json:"mime"`
	Scale      int    `json:"scale"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	FrameCount int    `json:"frameCount"`
	Size       int    `json:"size"`
}

// ---- normalisation ----

var mimeFormat = map[string]emote.Format{
	"image/webp": emote.FormatWEBP,
	"image/avif": emote.FormatAVIF,
	"image/gif":  emote.FormatGIF,
	"image/png":  emote.FormatPNG,
}

var formatRank = map[emote.Format]int{
	emote.FormatWEBP: 0,
	emote.FormatAVIF: 1,
	emote.FormatGIF:  2,
	emote.FormatPNG:  3,
}

func normalise(it item) (emote.Emote, bool) {
	if it.Emote == nil || it.Emote.ID == "" {
		return emote.Emote{}, false
	}
	code := it.Alias
	if code == "" {
		code = it.Emote.DefaultName
	}
	if code == "" {
		return emote.Emote{}, false
	}
	imgs := make([]emote.Image, 0, len(it.Emote.Images))
	for _, im := range it.Emote.Images {
		f, ok := mimeFormat[strings.ToLower(im.Mime)]
		if !ok || im.URL == "" || im.Scale < 1 || im.Scale > 4 {
			continue
		}
		imgs = append(imgs, emote.Image{
			Scale:    im.Scale,
			Format:   f,
			Animated: im.FrameCount > 1,
			URL:      im.URL,
			Width:    im.Width,
			Height:   im.Height,
		})
	}
	slices.SortStableFunc(imgs, func(a, b emote.Image) int {
		if c := cmp.Compare(a.Scale, b.Scale); c != 0 {
			return c
		}
		if c := cmp.Compare(formatRank[a.Format], formatRank[b.Format]); c != 0 {
			return c
		}
		return cmpBool(a.Animated, b.Animated)
	})
	return emote.Emote{
		ID:        it.Emote.ID,
		Code:      code,
		Provider:  emote.SevenTV,
		Animated:  it.Emote.Flags.Animated,
		ZeroWidth: it.Flags.ZeroWidth,
		Images:    imgs,
	}, true
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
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
