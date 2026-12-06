// Package twitch implements the Twitch emote provider and the Twitch user
// resolver on top of the Helix API, authenticated with an app access token
// obtained through the client-credentials grant.
package twitch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/upstream"
)

// Default endpoints.
const (
	DefaultHelixURL = "https://api.twitch.tv/helix"
	DefaultTokenURL = "https://id.twitch.tv/oauth2/token" //nolint:gosec // G101: a URL, not a credential
)

// Config holds Twitch application credentials and (for tests) endpoints.
type Config struct {
	ClientID     string
	ClientSecret string
	// HelixURL defaults to DefaultHelixURL.
	HelixURL string
	// TokenURL defaults to DefaultTokenURL.
	TokenURL string
}

// Helix is an authenticated Helix caller shared by Provider and
// UserResolver. It is safe for concurrent use.
type Helix struct {
	c        *upstream.Client
	baseURL  string
	clientID string
	tokens   *TokenSource
}

// NewHelix validates cfg and returns a Helix caller. No request is made
// until the first call.
func NewHelix(c *upstream.Client, cfg Config) (*Helix, error) {
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("twitch: client id and client secret are required")
	}
	if cfg.HelixURL == "" {
		cfg.HelixURL = DefaultHelixURL
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = DefaultTokenURL
	}
	return &Helix{
		c:        c,
		baseURL:  strings.TrimRight(cfg.HelixURL, "/"),
		clientID: cfg.ClientID,
		tokens:   NewTokenSource(c, cfg.TokenURL, cfg.ClientID, cfg.ClientSecret),
	}, nil
}

// get performs an authenticated Helix GET. A 401 invalidates the app token
// and the request is retried exactly once with a fresh token. 404 maps to
// provider.ErrNotFound.
func (h *Helix) get(ctx context.Context, path string, q url.Values, out any) error {
	u := h.baseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	for attempt := 0; ; attempt++ {
		tok, err := h.tokens.Token(ctx)
		if err != nil {
			return fmt.Errorf("twitch: app token: %w", err)
		}
		err = h.c.GetJSON(ctx, u, out,
			upstream.WithHeader("Client-Id", h.clientID),
			upstream.WithHeader("Authorization", "Bearer "+tok))
		switch {
		case err == nil:
			return nil
		case upstream.IsStatus(err, 401) && attempt == 0:
			h.tokens.Invalidate(tok)
			continue
		case upstream.IsStatus(err, 404):
			return fmt.Errorf("twitch: %w: %w", provider.ErrNotFound, err)
		default:
			return fmt.Errorf("twitch: %w", err)
		}
	}
}

// TokenSource manages a Twitch app access token (client-credentials grant).
// Concurrent callers needing a token share a single in-flight request.
type TokenSource struct {
	c            *upstream.Client
	tokenURL     string
	clientID     string
	clientSecret string
	now          func() time.Time

	mu       sync.Mutex
	token    string
	expiry   time.Time
	inflight *tokenCall
}

type tokenCall struct {
	done  chan struct{}
	token string
	err   error
}

// Token lifetime handling.
const (
	maxEarlyRefresh  = 10 * time.Minute
	fallbackLifetime = 5 * time.Minute // when expires_in is missing
	tokenFetchBudget = 30 * time.Second

	maxLifetimeSeconds = 365 * 24 * 60 * 60
)

// NewTokenSource returns a TokenSource for the given application.
func NewTokenSource(c *upstream.Client, tokenURL, clientID, clientSecret string) *TokenSource {
	return &TokenSource{c: c, tokenURL: tokenURL, clientID: clientID, clientSecret: clientSecret, now: time.Now}
}

// Token returns a valid app access token, fetching one if none is cached or
// the cached one is about to expire.
func (ts *TokenSource) Token(ctx context.Context) (string, error) {
	ts.mu.Lock()
	if ts.token != "" && ts.now().Before(ts.expiry) {
		tok := ts.token
		ts.mu.Unlock()
		return tok, nil
	}
	call := ts.inflight
	if call == nil {
		call = &tokenCall{done: make(chan struct{})}
		ts.inflight = call
		// The fetch is detached from this caller's cancellation so that one
		// impatient caller cannot fail every waiter; it is bounded by
		// tokenFetchBudget and the upstream client's own timeout.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenFetchBudget)
		go func() {
			defer cancel()
			ts.fetch(fctx, call)
		}()
	}
	ts.mu.Unlock()

	select {
	case <-call.done:
		return call.token, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Invalidate drops the cached token if it is still tok (so a burst of 401s
// for the same token causes a single refresh).
func (ts *TokenSource) Invalidate(tok string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.token == tok {
		ts.token = ""
		ts.expiry = time.Time{}
	}
}

func (ts *TokenSource) fetch(ctx context.Context, call *tokenCall) {
	tok, lifetime, err := ts.request(ctx)
	ts.mu.Lock()
	if err == nil {
		ts.token = tok
		ts.expiry = ts.now().Add(lifetime - earlyRefresh(lifetime))
	}
	ts.inflight = nil
	ts.mu.Unlock()
	call.token, call.err = tok, err
	close(call.done)
}

func earlyRefresh(lifetime time.Duration) time.Duration {
	return min(lifetime/10, maxEarlyRefresh)
}

func (ts *TokenSource) request(ctx context.Context) (string, time.Duration, error) {
	form := url.Values{}
	form.Set("client_id", ts.clientID)
	form.Set("client_secret", ts.clientSecret)
	form.Set("grant_type", "client_credentials")
	var resp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := ts.c.PostForm(ctx, ts.tokenURL, form, &resp); err != nil {
		return "", 0, err
	}
	if resp.AccessToken == "" {
		return "", 0, errors.New("twitch: token endpoint returned an empty access_token")
	}
	var lifetime time.Duration
	switch {
	case resp.ExpiresIn <= 0:
		lifetime = fallbackLifetime
	case resp.ExpiresIn > maxLifetimeSeconds:
		lifetime = maxLifetimeSeconds * time.Second
	default:
		lifetime = time.Duration(resp.ExpiresIn) * time.Second
	}
	return resp.AccessToken, lifetime, nil
}
