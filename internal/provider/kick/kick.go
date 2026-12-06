// Package kick implements the EXPERIMENTAL Kick emote provider and Kick
// channel directory.
//
// Kick has no official, unauthenticated emote API. This package reads one
// undocumented website endpoint, GET https://kick.com/emotes/{slug}, which
// answers a JSON array of emote groups:
//
//	[{"id":668,"user_id":676,"slug":"xqc","emotes":[…],"user":{"username":"xQc","profile_pic":"…"},…},
//	 {"id":"Global","name":"Global","emotes":[…]},
//	 {"id":"Emoji","name":"Emojis","emotes":[…]}]
//
// The first group (absent for slugs that are not channels, such as "kick")
// is the channel itself; Global and Emojis are Kick's global emotes. Groups
// are identified by shape and value, never by position, and any of them may
// be missing. The endpoint may change or disappear without notice; a non-JSON
// answer (an anti-bot challenge page, a 403) is an upstream failure. Only
// the default User-Agent and Accept: application/json are sent: no browser
// impersonation, cookies or other workarounds.
package kick

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

// Default endpoints.
const (
	// DefaultBaseURL is the Kick website; emotes are read from
	// DefaultBaseURL + "/emotes/{slug}".
	DefaultBaseURL = "https://kick.com"
	// DefaultCDNURL serves emote images at /emotes/{id}/fullsize. This is
	// the well-known pattern Kick's own web client uses; it could not be
	// verified from the environment this provider was written in
	// (files.kick.com was unreachable there).
	DefaultCDNURL = "https://files.kick.com"
)

// GlobalSlug is the slug whose document carries only the Global and Emojis
// groups: the source of Kick's global emotes.
const GlobalSlug = "kick"

// MaxLoginLen bounds a Kick slug.
const MaxLoginLen = 40

// Provider is the Kick provider and channel directory. It is safe for
// concurrent use.
type Provider struct {
	c       *upstream.Client
	baseURL string
	cdnURL  string
}

var (
	_ provider.Provider  = (*Provider)(nil)
	_ provider.Directory = (*Provider)(nil)
)

// Option configures a Provider.
type Option func(*Provider)

// WithBaseURL overrides the website base URL (default DefaultBaseURL).
func WithBaseURL(u string) Option {
	return func(p *Provider) { p.baseURL = strings.TrimRight(u, "/") }
}

// WithCDNURL overrides the image base URL used in emitted image URLs.
func WithCDNURL(u string) Option {
	return func(p *Provider) { p.cdnURL = strings.TrimRight(u, "/") }
}

// New returns a Kick provider using the shared upstream client.
func New(c *upstream.Client, opts ...Option) *Provider {
	p := &Provider{c: c, baseURL: DefaultBaseURL, cdnURL: DefaultCDNURL}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Name implements provider.Provider.
func (p *Provider) Name() emote.Provider { return emote.Kick }

// Platform implements provider.Directory.
func (p *Provider) Platform() emote.Platform { return emote.PlatformKick }

// NormalizeLogin implements provider.Directory: a slug is lower-cased and
// must be 1-40 of [a-z0-9_-].
func (p *Provider) NormalizeLogin(input string) (string, bool) { return NormalizeSlug(input) }

// NormalizeSlug lower-cases s and reports whether it is a plausible Kick
// channel slug (1-40 of [a-z0-9_-]).
func NormalizeSlug(s string) (string, bool) {
	if len(s) == 0 || len(s) > MaxLoginLen {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "", false
		}
	}
	return strings.ToLower(s), true
}

// Global implements provider.Provider: the Global group followed by the
// Emojis group of the "kick" document.
func (p *Provider) Global(ctx context.Context) ([]emote.Emote, error) {
	d, err := p.fetch(ctx, GlobalSlug)
	if err != nil {
		// A missing global document is a failure, never a cacheable
		// "not found".
		if errors.Is(err, provider.ErrNotFound) {
			return nil, fmt.Errorf("kick: global emotes: document for %q not found", GlobalSlug)
		}
		return nil, err
	}
	if d.global == nil && d.emoji == nil {
		return nil, errors.New("kick: global emotes: no Global or Emojis group in the response")
	}
	out := make([]emote.Emote, 0, lenOf(d.global)+lenOf(d.emoji))
	out = p.appendEmotes(out, d.global)
	out = p.appendEmotes(out, d.emoji)
	return out, nil
}

// Channel implements provider.Provider: the channel group's emotes. ch must
// be a Kick channel with its slug in ch.Login (the Kick endpoint is keyed
// by slug); ch.ID, when set, must match the slug's user id.
func (p *Provider) Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	if ch.Platform != emote.PlatformKick {
		return nil, fmt.Errorf("kick: platform %q: %w", ch.Platform, provider.ErrNotFound)
	}
	slug, ok := NormalizeSlug(ch.Login)
	if !ok {
		return nil, fmt.Errorf("kick: channel %q has no valid slug: %w", ch.ID, provider.ErrNotFound)
	}
	doc, err := p.Lookup(ctx, slug)
	if err != nil {
		return nil, err
	}
	if ch.ID != "" && doc.ID != ch.ID {
		return nil, fmt.Errorf("kick: slug %q now belongs to user %s, not %s: %w", slug, doc.ID, ch.ID, provider.ErrNotFound)
	}
	return doc.Emotes, nil
}

// Lookup implements provider.Directory: one request returns the channel and
// its emotes.
func (p *Provider) Lookup(ctx context.Context, login string) (provider.ChannelDocument, error) {
	slug, ok := NormalizeSlug(login)
	if !ok {
		return provider.ChannelDocument{}, fmt.Errorf("kick: invalid slug %q: %w", login, provider.ErrNotFound)
	}
	d, err := p.fetch(ctx, slug)
	if err != nil {
		return provider.ChannelDocument{}, err
	}
	ch := d.channel
	if ch == nil {
		if d.global == nil && d.emoji == nil {
			return provider.ChannelDocument{}, errors.New("kick: unrecognised response: no channel, Global or Emojis group")
		}
		return provider.ChannelDocument{}, fmt.Errorf("kick: %q is not a channel: %w", slug, provider.ErrNotFound)
	}
	id := string(ch.UserID)
	if id == "" && ch.User != nil {
		id = string(ch.User.ID)
	}
	if id == "" {
		return provider.ChannelDocument{}, fmt.Errorf("kick: channel %q has no user id", slug)
	}
	doc := provider.ChannelDocument{ID: id, Login: slug, DisplayName: slug}
	if s, ok := NormalizeSlug(ch.Slug); ok {
		doc.Login = s
	}
	if ch.User != nil {
		if ch.User.Username != "" {
			doc.DisplayName = ch.User.Username
		}
		doc.Avatar = ch.User.ProfilePic
	}
	doc.Emotes = p.appendEmotes(make([]emote.Emote, 0, len(ch.Emotes)), ch)
	return doc, nil
}

// ---- wire --------------------------------------------------------------------

// document is a parsed /emotes/{slug} answer; any group may be nil.
type document struct {
	channel, global, emoji *group
}

type group struct {
	ID     flexString `json:"id"`
	Name   string     `json:"name"`
	Slug   string     `json:"slug"`
	UserID flexString `json:"user_id"`
	// Emotes are decoded one by one, so a malformed emote is skipped
	// without losing its group.
	Emotes []json.RawMessage `json:"emotes"`
	User   *struct {
		ID         flexString `json:"id"`
		Username   string     `json:"username"`
		ProfilePic string     `json:"profile_pic"`
	} `json:"user"`
}

type wireEmote struct {
	ID   flexString `json:"id"`
	Name string     `json:"name"`
}

// flexString accepts a JSON string or number (and null as "").
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0 || bytes.Equal(b, []byte("null")):
		*f = ""
		return nil
	case b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	if _, err := strconv.ParseInt(string(n), 10, 64); err != nil {
		return fmt.Errorf("kick: id %s is not an integer", n)
	}
	*f = flexString(n)
	return nil
}

func (p *Provider) fetch(ctx context.Context, slug string) (*document, error) {
	var raw []json.RawMessage
	if err := p.c.GetJSON(ctx, p.baseURL+"/emotes/"+url.PathEscape(slug), &raw); err != nil {
		if upstream.IsStatus(err, 404) {
			return nil, fmt.Errorf("kick: %w: %w", provider.ErrNotFound, err)
		}
		return nil, fmt.Errorf("kick: %w", err)
	}
	d := &document{}
	for _, r := range raw {
		var g group
		if json.Unmarshal(r, &g) != nil {
			continue // an unexpected group shape must not sink the others
		}
		switch {
		case g.Slug != "" && (g.UserID != "" || g.User != nil):
			if d.channel == nil {
				d.channel = &g
			}
		case g.ID == "Global":
			if d.global == nil {
				d.global = &g
			}
		case g.ID == "Emoji":
			if d.emoji == nil {
				d.emoji = &g
			}
		}
	}
	return d, nil
}

func lenOf(g *group) int {
	if g == nil {
		return 0
	}
	return len(g.Emotes)
}

// appendEmotes normalises g's emotes. Kick reports no animation, zero-width
// or size information, and no format: each emote gets exactly one image,
// the full-size rendition at scale 1 with format "unknown".
func (p *Provider) appendEmotes(out []emote.Emote, g *group) []emote.Emote {
	if g == nil {
		return out
	}
	for _, r := range g.Emotes {
		var w wireEmote
		if json.Unmarshal(r, &w) != nil || w.ID == "" || w.Name == "" {
			continue
		}
		id := string(w.ID)
		out = append(out, emote.Emote{
			ID:       id,
			Code:     w.Name,
			Provider: emote.Kick,
			Images: []emote.Image{{
				Scale:  1,
				Format: emote.FormatUnknown,
				URL:    p.cdnURL + "/emotes/" + url.PathEscape(id) + "/fullsize",
			}},
		})
	}
	return out
}
