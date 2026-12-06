# Adding an emote provider

A provider turns one upstream emote API into normalised `emote.Emote` values.
Everything else (caching, aggregation, pre-encoding, HTTP, metrics) is
provider-agnostic. This walk-through uses a fictional provider `xyz`; the
BetterTTV provider (`internal/provider/bttv`) is the smallest real example to
copy from.

New providers are available in **v2 only**. v1 is deprecated and frozen: its service names
and its numeric `provider` field cover exactly Twitch, 7TV, BetterTTV and
FrankerFaceZ, and emotes of any other provider are skipped by the v1 encoder.

## 1. Name the provider

Add a constant to `internal/emote/emote.go`:

```go
const (
	Twitch  Provider = "twitch"
	SevenTV Provider = "7tv"
	BTTV    Provider = "bttv"
	FFZ     Provider = "ffz"
	Kick    Provider = "kick" // experimental
	XYZ     Provider = "xyz"  // new
)
```

The string is public: it is what clients write in `{providers}` and what v2
returns in `"provider"`. Use lower case letters and digits only; `.` and `,`
separate providers in URLs, and `all` and `all-experimental` are reserved.

## 2. Implement `provider.Provider`

Create `internal/provider/xyz/xyz.go`. The contract (`internal/provider/provider.go`):

```go
type Provider interface {
	Name() emote.Provider
	Global(ctx context.Context) ([]emote.Emote, error)
	Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error)
}
```

Rules every implementation must follow:

- **Use the shared `*upstream.Client`** for all HTTP (`GetJSON`, `PostJSON`
  with `upstream.Idempotent()` for read-only GraphQL). It applies the timeout,
  the body size limit, one retry, per-host concurrency limits and metrics.
  Never create your own `http.Client`.
- **No caching** in the provider; the cache layer wraps it.
- **Honour `ctx`**, be safe for concurrent use, and never panic or exit on
  malformed upstream data: skip broken emotes (missing id or code) instead.
- **Return emotes in upstream order.**
- **Not found is not an error.** When the upstream says authoritatively that
  the channel has no presence there (HTTP 404, an empty user, no emote set),
  return an error wrapping `provider.ErrNotFound`:
  `fmt.Errorf("xyz: %w: %w", provider.ErrNotFound, err)`. It is cached for
  `CACHE_NEGATIVE_TTL` and shown to clients as an empty list with status
  `not_found`. Any other error is treated as a transient failure: stale data
  is served instead and nothing is cached.
- **Validate the channel reference** before calling upstream. `ch.Platform`
  is the channel's platform (`emote.PlatformTwitch`, or the experimental
  `emote.PlatformKick`) and `ch.ID` its numeric user id there; `ch.Login` is an
  optional login hint (the Kick slug). Reject platforms the upstream does not
  know with `provider.ErrNotFound` (as `bttv` does) so v2 reports
  `not_found` without a request; `seventv` shows how to map several platforms.
- **Normalise images completely**: one `emote.Image` per rendition (scale 1-4,
  format, animated flag, absolute URL, width/height when known), ordered by
  scale, then format in the order webp, avif, gif, png, static before animated.
  Set `Emote.Animated` and `Emote.ZeroWidth` (overlay emotes).
- Allow tests to point the provider at a fake server through an option, e.g.
  `WithBaseURL(u string) Option`.

Skeleton:

```go
package xyz

const DefaultBaseURL = "https://api.xyz.example/v1"

type Provider struct {
	c       *upstream.Client
	baseURL string
}

var _ provider.Provider = (*Provider)(nil)

type Option func(*Provider)

func WithBaseURL(u string) Option { return func(p *Provider) { p.baseURL = strings.TrimRight(u, "/") } }

func New(c *upstream.Client, opts ...Option) *Provider {
	p := &Provider{c: c, baseURL: DefaultBaseURL}
	for _, o := range opts {
		o(p)
	}
	return p
}

func (p *Provider) Name() emote.Provider { return emote.XYZ }

func (p *Provider) Global(ctx context.Context) ([]emote.Emote, error) {
	var raw []wireEmote
	if err := p.c.GetJSON(ctx, p.baseURL+"/emotes/global", &raw); err != nil {
		return nil, fmt.Errorf("xyz: %w", err)
	}
	return normalise(raw), nil
}

func (p *Provider) Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	// validate ch, fetch, map 404 to provider.ErrNotFound, normalise
}
```

## 3. Record fixtures and write tests

Tests never touch the network. Save real upstream responses under
`testdata/upstream/xyz/` (for example `global.json`, `channel_<id>.json` and
`channel_missing.json` for the not-found answer), then serve them from an
`httptest.Server` and point the provider at it. `internal/provider/bttv/bttv_test.go`
shows the pattern: a route table mapping paths to status and fixture, a
provider built with `upstream.New(upstream.WithRetryBackoff(time.Millisecond))`.

Cover at least: global and channel normalisation (ids, codes, image URLs and
order, animated and zero-width flags), not found (`errors.Is(err,
provider.ErrNotFound)`), upstream 5xx and malformed JSON (an error that is
*not* `ErrNotFound`), and a cancelled context.

## 4. Register it

Providers are constructed and registered in `newProviders` in
`cmd/temotes/serve.go`:

```go
regs := []provider.Registration{
	{Provider: twitch.NewProvider(helix)},
	{Provider: seventv.New(c, sevenOpts...)},
	{Provider: bttv.New(c, bttvOpts...)},
	{Provider: ffz.New(c, ffzOpts...)},
	{Provider: xyz.New(c, xyzOpts...)}, // new
}
// experimental providers (Kick) are appended after the stable ones
reg, err := provider.NewRegistryOf(regs...)
```

`serveHooks` in the same file lets the command's tests point each provider at
a fake upstream; add an `xyzURL` field and pass it through `xyz.WithBaseURL`
like the others. The per-host concurrency limits live in `hostLimits` there
too (hosts without an entry get the default of 32 in-flight requests).

The registry order is the canonical order: it is the order of `all` and of
`/v2/providers`. Append new providers at the end so existing clients' `all`
responses keep their order. At most `service.MaxProviders` (8) providers can
be registered.

**Experimental providers.** A provider built on an unofficial or unstable
upstream is registered with the `Experimental` attribute:

```go
regs = append(regs, provider.Registration{Provider: xyz.New(c, xyzOpts...), Experimental: true})
reg, err := provider.NewRegistryOf(regs...)
```

The attribute is the only switch: `Registry.Stable()` (v2's `all`) leaves it
out, `all-experimental` and `/v2/providers` (with `"experimental": true`)
include it, and the pre-warmer skips it. No parser or handler changes are
needed. Register experimental providers after the stable ones, give them a
`*_ENABLED` setting, and label them experimental in the OpenAPI text and the
docs (see Kick).

**Providers that are also a platform's directory.** If the upstream returns a
channel of a new platform together with its emotes in one document keyed by
login (Kick), implement `provider.Directory` as well (`Platform`,
`NormalizeLogin`, `Lookup`). The service then resolves that platform's
channels (`/v2/channels/{platform}/...`) through a cached document and serves
the provider's channel set from the same entry, so one upstream request
answers both. Add the platform constant to `internal/emote` and to
`v2.Platforms`.

Also add the provider to `v2.DefaultProviders` (stable) or
`v2.DefaultExperimental` in `internal/httpapi/v2/v2.go`, which list the
providers in the OpenAPI document generated without a running service.

## 5. Regenerate the OpenAPI document and update the docs

```sh
make openapi   # rewrites web/openapi/v2.yaml; commit it (CI checks for drift)
make test lint
```

Add the provider to the provider list in `README.md`, and, if it pulls in a new
module, to `LICENSE_OF_DEPENDENCIES.md`.

Upstream metrics are labelled by host name, so the new provider shows up
in `temotes_upstream_requests_total` without further changes.
