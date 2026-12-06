package twitch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/adiq/temotes/internal/provider"
)

// User is a resolved Twitch user.
type User struct {
	ID          string
	Login       string
	DisplayName string
	Avatar      string
}

// UserResolver looks up Twitch users by login or id. It is safe for
// concurrent use.
type UserResolver struct {
	h *Helix
}

// NewUserResolver returns a resolver using h.
func NewUserResolver(h *Helix) *UserResolver { return &UserResolver{h: h} }

var loginRE = regexp.MustCompile(`^[a-zA-Z0-9_]{1,25}$`)

// User resolves loginOrID. Input that is not a syntactically valid Twitch
// login returns provider.ErrNotFound without calling Twitch. Input that
// parses as a non-zero integer is looked up as a user id (legacy rule),
// anything else as a case-insensitive login.
func (r *UserResolver) User(ctx context.Context, loginOrID string) (User, error) {
	if !loginRE.MatchString(loginOrID) {
		return User{}, fmt.Errorf("twitch: invalid login %q: %w", loginOrID, provider.ErrNotFound)
	}
	q := url.Values{}
	if n, err := strconv.ParseUint(loginOrID, 10, 64); err == nil && n != 0 {
		q.Set("id", strconv.FormatUint(n, 10))
	} else {
		q.Set("login", strings.ToLower(loginOrID))
	}
	var resp struct {
		Data []struct {
			ID              string `json:"id"`
			Login           string `json:"login"`
			DisplayName     string `json:"display_name"`
			ProfileImageURL string `json:"profile_image_url"`
		} `json:"data"`
	}
	if err := r.h.get(ctx, "/users", q, &resp); err != nil {
		return User{}, err
	}
	if len(resp.Data) == 0 {
		return User{}, fmt.Errorf("twitch: user %q: %w", loginOrID, provider.ErrNotFound)
	}
	d := resp.Data[0]
	if d.ID == "" {
		return User{}, errors.New("twitch: users response without id")
	}
	return User{ID: d.ID, Login: d.Login, DisplayName: d.DisplayName, Avatar: d.ProfileImageURL}, nil
}
