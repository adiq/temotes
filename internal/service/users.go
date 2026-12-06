package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/cespare/xxhash/v2"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
)

// User is a resolved channel owner.
type User struct {
	Platform    emote.Platform `json:"platform"`
	ID          string         `json:"id"`
	Login       string         `json:"login"`
	DisplayName string         `json:"display_name"`
	Avatar      string         `json:"avatar"`
}

// Ref is the user's channel reference.
func (u User) Ref() emote.ChannelRef {
	p := u.Platform
	if p == "" {
		p = emote.PlatformTwitch
	}
	return emote.ChannelRef{Platform: p, ID: u.ID}
}

// Hash is a stable content hash of the user's fields.
func (u User) Hash() uint64 {
	h := xxhash.Sum64String(string(u.Platform))
	for _, s := range [...]string{u.ID, u.Login, u.DisplayName, u.Avatar} {
		h = h*0x9E3779B97F4A7C15 ^ xxhash.Sum64String(s)
	}
	return h
}

type userCodec struct{}

func (userCodec) Encode(u User) ([]byte, error) { return json.Marshal(u) }
func (userCodec) Decode(b []byte) (User, error) {
	var u User
	err := json.Unmarshal(b, &u)
	return u, err
}

// ParseLegacyID implements the v1 rule for a channel path segment: input
// that parses as a non-zero base-10 integer (after lower-casing) is a
// channel id, used as is without asking Twitch. It returns the canonical
// decimal form. Anything else is a login.
func ParseLegacyID(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	// Common case: canonical digits, no allocation.
	if s[0] >= '1' && s[0] <= '9' && len(s) <= 18 && allDigits(s) {
		return s, true
	}
	n, err := strconv.ParseInt(strings.ToLower(s), 10, 64)
	if err != nil || n == 0 {
		return "", false
	}
	return strconv.FormatInt(n, 10), true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validChannelInput mirrors the resolver's accepted syntax (a Twitch login:
// 1-25 of [A-Za-z0-9_]) so junk never reaches, or fills, the cache.
func validChannelInput(s string) bool {
	if len(s) == 0 || len(s) > 25 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// ErrUserNotFound is returned (wrapped) by ResolveChannel when the user does
// not exist or the input cannot be a channel. It wraps provider.ErrNotFound.
var ErrUserNotFound = fmt.Errorf("user not found: %w", provider.ErrNotFound)

// ResolveChannel resolves a Twitch login or numeric id to the user, through
// its own cache (by id for numeric non-zero input, else by lower-cased
// login; misses are cached for NegativeTTL). Unknown users yield an error
// wrapping ErrUserNotFound; other errors are upstream failures.
func (s *Service) ResolveChannel(ctx context.Context, input string) (User, error) {
	if s.resolve == nil {
		return User{}, fmt.Errorf("service: no channel resolver configured")
	}
	if !validChannelInput(input) {
		return User{}, ErrUserNotFound
	}
	c, key, query := s.byLogin, input, input
	if n, err := strconv.ParseUint(input, 10, 64); err == nil && n != 0 {
		c = s.byID
		if input[0] == '0' {
			key = strconv.FormatUint(n, 10)
		}
		query = key
	} else if hasUpper(input) {
		key = strings.ToLower(input)
		query = key
	}
	if u, m, ok := c.GetFresh(key, s.userPolicy); ok {
		if m.NotFound {
			return User{}, ErrUserNotFound
		}
		return u, nil
	}
	u, m, err := c.Get(ctx, key, s.userPolicy, func(ctx context.Context) (User, error) {
		u, err := s.resolve(ctx, query)
		if err != nil {
			return User{}, err
		}
		if u.Platform == "" {
			u.Platform = emote.PlatformTwitch
		}
		return u, nil
	})
	switch {
	case err != nil:
		if errorsIsNotFound(err) {
			return User{}, ErrUserNotFound
		}
		return User{}, err
	case m.NotFound:
		return User{}, ErrUserNotFound
	}
	return u, nil
}

func errorsIsNotFound(err error) bool {
	for e := err; e != nil; {
		if e == provider.ErrNotFound {
			return true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			break
		}
		e = u.Unwrap()
	}
	return isNotFound(err)
}

func hasUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return true
		}
	}
	return false
}
