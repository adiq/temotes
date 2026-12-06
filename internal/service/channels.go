package service

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/adiq/temotes/internal/cache"
	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
)

// Channels of platforms other than Twitch are resolved through a provider
// that implements provider.Directory (Kick). Its upstream returns the
// channel together with that provider's emotes for it, so the service
// caches the whole document once, keyed "<platform>:<login>" in the
// CacheChannels cache, under the channel-emotes policy (soft/hard TTL,
// stale-if-error, negative caching; there is no separate long-lived
// identity source for such platforms). ResolveOn reads the User from it and
// Emotes reads the directory provider's channel Set from it, so a cold
// request for a channel and its emotes costs one upstream call and a warm
// one none.

// ErrUnknownPlatform is returned by ResolveOn for a platform without a
// registered directory.
var ErrUnknownPlatform = errors.New("service: unknown platform")

// channelDoc is one cached directory document.
type channelDoc struct {
	user User
	set  *Set
}

// Platforms returns the platforms channels can be resolved on: Twitch, then
// every directory platform in registry order. The slice must not be
// modified.
func (s *Service) Platforms() []emote.Platform { return s.platforms }

// ResolveOn resolves a channel on platform. Twitch ("" too) is
// ResolveChannel. On a directory platform the input is always a login,
// normalised by the directory; input that cannot be a login is not found
// without any upstream call (and without caching). Unknown channels yield
// an error wrapping ErrUserNotFound; other errors are upstream failures.
func (s *Service) ResolveOn(ctx context.Context, platform emote.Platform, input string) (User, error) {
	if platform == "" || platform == emote.PlatformTwitch {
		return s.ResolveChannel(ctx, input)
	}
	d, ok := s.dirs[platform]
	if !ok {
		return User{}, fmt.Errorf("%w %q", ErrUnknownPlatform, platform)
	}
	login, ok := d.NormalizeLogin(input)
	if !ok {
		return User{}, ErrUserNotFound
	}
	doc, m, err := s.document(ctx, d, docKey(platform, login), login)
	switch {
	case err != nil:
		if IsNotFound(err) {
			return User{}, ErrUserNotFound
		}
		return User{}, err
	case m.NotFound || doc == nil:
		return User{}, ErrUserNotFound
	}
	return doc.user, nil
}

func docKey(p emote.Platform, login string) string { return string(p) + ":" + login }

// document reads one directory document through the cache.
func (s *Service) document(ctx context.Context, d provider.Directory, key, login string) (*channelDoc, cache.Meta, error) {
	if v, m, ok := s.docs.GetFresh(key, s.channelPolicy); ok {
		return v, m, nil
	}
	return s.docs.Get(ctx, key, s.channelPolicy, s.docLoader(d, login))
}

func (s *Service) docLoader(d provider.Directory, login string) cache.Loader[*channelDoc] {
	return func(ctx context.Context) (*channelDoc, error) {
		cd, err := d.Lookup(ctx, login)
		if err != nil {
			return nil, err
		}
		if cd.ID == "" {
			return nil, fmt.Errorf("service: %s directory returned a channel without id", d.Platform())
		}
		u := User{Platform: d.Platform(), ID: cd.ID, Login: cd.Login, DisplayName: cd.DisplayName, Avatar: cd.Avatar}
		if u.Login == "" {
			u.Login = login
		}
		return &channelDoc{user: u, set: buildSet(d.Name(), cd.Emotes, s.encoders)}, nil
	}
}

// nativeDirectory returns the directory whose document carries provider
// p's set for the channel of scope, and the document key, if any.
func (s *Service) nativeDirectory(scope Scope, p emote.Provider) (provider.Directory, string, bool) {
	if !scope.isChannel || len(s.dirs) == 0 {
		return nil, "", false
	}
	d, ok := s.dirs[scope.channel.Platform]
	if !ok || d.Name() != p {
		return nil, "", false
	}
	login, ok := d.NormalizeLogin(scope.channel.Login)
	if !ok {
		return nil, "", false
	}
	return d, docKey(scope.channel.Platform, login), true
}

// docSet is the set of a document read for scope; a document that now
// belongs to another user (the login was reassigned) counts as not found.
func docSet(doc *channelDoc, m *cache.Meta, scope Scope) *Set {
	if doc == nil {
		return nil
	}
	if doc.user.ID != scope.channel.ID {
		m.NotFound = true
		return nil
	}
	return doc.set
}

func weighDoc(d *channelDoc) uint32 {
	n := 64 + len(d.user.ID) + len(d.user.Login) + len(d.user.DisplayName) + len(d.user.Avatar)
	if d.set != nil {
		n += int(d.set.weight)
	}
	return uint32(min(n, 1<<32-1))
}

// docCodecVersion prefixes every encoded document.
const docCodecVersion = 1

// docCodec stores the user as JSON and the set with setCodec.
type docCodec struct{ sets setCodec }

func (c docCodec) Encode(d *channelDoc) ([]byte, error) {
	if d == nil || d.set == nil {
		return nil, errors.New("service: nil channel document")
	}
	u, err := json.Marshal(d.user)
	if err != nil {
		return nil, err
	}
	set, err := c.sets.Encode(d.set)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 0, 1+binary.MaxVarintLen64+len(u)+len(set))
	b = append(b, docCodecVersion)
	b = appendStr(b, string(u))
	return append(b, set...), nil
}

func (c docCodec) Decode(b []byte) (*channelDoc, error) {
	r := reader{b: b}
	if v := r.byte(); v != docCodecVersion {
		return nil, fmt.Errorf("service: channel document codec version %d, want %d", v, docCodecVersion)
	}
	u := r.str()
	if r.err != nil {
		return nil, r.err
	}
	d := &channelDoc{}
	if err := json.Unmarshal([]byte(u), &d.user); err != nil {
		return nil, err
	}
	set, err := c.sets.Decode(r.b)
	if err != nil {
		return nil, err
	}
	d.set = set
	return d, nil
}
