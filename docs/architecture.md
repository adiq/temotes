# Architecture

temotes is a single Go binary with no runtime dependencies besides the
upstream APIs (Twitch, 7TV, BetterTTV, FrankerFaceZ and, experimentally,
Kick) and, optionally, Redis or Valkey. This page describes how a
request is answered and where the code lives.

## Packages

| Package | Responsibility |
|---|---|
| `cmd/temotes` | Entry point: subcommands (`serve`, `healthcheck`, `openapi`, `version`), wiring, listeners, graceful shutdown. |
| `internal/config` | Loads and validates configuration from the environment (`FOO` / `FOO_FILE`), collecting every error at once. |
| `internal/emote` | Provider-independent domain model: `Emote`, `Image`, `Provider`, `Platform`, `ChannelRef`. |
| `internal/upstream` | The one HTTP client every provider uses: timeouts, body size limit, one retry for idempotent requests, per-host concurrency limits, metrics hook. |
| `internal/provider` | The `Provider` interface, the optional `Directory` interface (channel lookup of a non-Twitch platform) and the `Registry` (with its `Experimental` registration attribute). Sub-packages `twitch`, `seventv`, `bttv`, `ffz` and `kick` (experimental) implement it and normalise upstream JSON into `emote.Emote`. `twitch` also resolves users through Helix; `kick` is also the Kick `Directory`. |
| `internal/cache` | Generic two-tier read-through cache with stale-while-revalidate, stale-if-error, negative caching and request coalescing. |
| `internal/store` | The shared tier's byte-level interface; `store/redis` (rueidis, Redis/Valkey) and `store/memory` implement it. |
| `internal/service` | Aggregation shared by all API versions: emote sets per provider and scope, channel resolution, the global-set pre-warmer, pre-encoded fragments and the assembled-response cache. |
| `internal/httpapi/v1`, `internal/httpapi/v2` | HTTP handlers and wire formats of each API version; `httpapi/apiutil` holds shared JSON and `Cache-Control` helpers. |
| `internal/httpx` | Transport-level middleware and helpers: panic recovery, client IP resolution, access log, metrics, CORS, rate limiting, compression, ETag/304 handling. |
| `internal/obs` | Logger factory and Prometheus metrics on a private registry; the private metrics/pprof mux. |

## Request flow

`internal/httpapi` builds one `http.ServeMux` (stdlib, Go 1.22 patterns):

| Route | Served by |
|---|---|
| `GET /livez`, `GET /readyz` | `httpapi` (plain text, never cached, not rate limited). `/readyz` fails while shutting down and when the Redis/Valkey `PING` fails. |
| `GET /v1/global/emotes/{services}`, `/v1/channel/{channel}/emotes/{services}`, `/v1/channel/{channel}/emotes/{services}/proxy`, `/v1/channel/{channel}/id` | `httpapi/v1`: hand-written handlers reproducing 1.x byte for byte, including its error precedence, case-insensitive paths and trailing slashes. v1 is deprecated: a middleware adds `Deprecation` and `Link` (RFC 9745) headers to every `/v1` response. |
| `GET /v2/providers`, `/v2/global/emotes/{providers}`, `/v2/channels/{platform}/{channel}`, `/v2/channels/{platform}/{channel}/emotes/{providers}`, `/v2/channels/{channel}/emotes/{providers}` (Twitch), `.../{code}/image` of each list route, `/v2/openapi.json`, `/v2/openapi.yaml` | `httpapi/v2`: [huma](https://huma.rocks) operations for routing, validation, RFC 9457 errors and the OpenAPI 3.1 document; the hot list routes still write pre-encoded bodies themselves. `{platform}` is `twitch` or (experimental, `KICK_ENABLED`) `kick`; unknown platforms are a 404. The platform-less channel routes mean Twitch and share handlers and cache entries with `/v2/channels/twitch/...`; the patterns have different segment counts, so they never overlap on the ServeMux. |
| anything else | JSON `404` (or `405` with `Allow` for a known path and another method); problem+json under `/v2/`. |

The private listener (`METRICS_ADDR`) has its own mux from `obs.DebugMux`:
`/metrics` and `/debug/pprof/`.

`cmd/temotes` wires everything: config → logger → metrics → optional Redis
store (must answer `PING` at startup) → shared upstream client with per-host
concurrency limits → provider registry → `service.Service` → response cache →
`httpapi.New`. On SIGTERM/SIGINT it marks itself not ready, stops the
pre-warmer, and drains connections for up to `SHUTDOWN_TIMEOUT`.

A channel emote request, e.g. `GET /v1/channel/adiq/emotes/7tv.bttv`:

1. **Middleware** (outermost first): panic recovery → client IP (honours
   `CLIENT_IP_HEADER` only from `TRUSTED_PROXIES`) → access log → metrics
   (labelled by route pattern) → CORS → v1 deprecation headers → rate
   limiter → compression.
2. **Resolve the channel.** A non-zero number is a Twitch user id and is used
   as is (v1 rule); anything else is a login, resolved through Twitch Helix
   via the user cache (`ResolveChannel`). Unknown users are cached as
   negative entries for `CACHE_NEGATIVE_TTL`.
3. **Parse** the provider list (`7tv.bttv`, `all`, ...) and validate it (v1
   does this after resolving the channel, as 1.x did).
4. **Fetch the sets.** `service.Emotes` looks up one cache entry per
   provider, keyed `set:<provider>:twitch:<user id>` (global:
   `set:<provider>:global`). If every set is fresh in memory this is a few map
   lookups with no goroutines; otherwise the missing ones are fetched
   concurrently. A failing provider never fails the request: it is reported
   with a status (`ok`, `degraded`, `not_found`, `unavailable`) and the API
   version decides how to present it.
5. **Assemble the response** from pre-encoded fragments (below), negotiate
   `Content-Encoding`, set `ETag` and `Cache-Control`, and answer `304 Not
   Modified` when `If-None-Match` matches.

## Cache tiers

The cached unit is an **emote set**: one provider's emotes for one scope.

```
request ─► in-process tier (otter, weight-bounded) ─► Redis/Valkey (optional) ─► provider
              hit: no I/O                               hit: one GET             miss: upstream API
```

- **Tier 1** is an in-process [otter](https://github.com/maypok86/otter) cache
  bounded by an estimate of each entry's resident size. `CACHE_MEMORY_MB` is
  split 7/8 for emote sets and 1/16 each for the user caches (by login, by id);
  with Kick enabled the emote sets get 13/16 and the Kick channel documents
  1/16.
- **Tier 2** is a `store.Store`: Redis/Valkey in production. Values are
  versioned envelopes (write time, writer's TTLs, flags) with the payload
  zstd-compressed above 1 KiB. Every replica computes the same age from the
  write time. Unparseable or unknown-version envelopes are treated as misses,
  so format changes never need a flush.
- **Freshness** per entry age, with soft TTL `S`, hard TTL `H = S ×
  CACHE_HARD_TTL_FACTOR`, both shortened by a deterministic per-entry jitter of
  up to 10%:
  - `age < S`: served as is.
  - `S ≤ age < H`: served (stale) and refreshed in the background, at most one
    refresh per key at a time; with Redis, the refresh first re-reads Redis
    (another replica may have refreshed already) and takes a short
    cross-replica lock.
  - `age ≥ H` or no entry: loaded synchronously. Concurrent callers share one
    load (singleflight), which runs detached from any single caller's
    cancellation.
  - Loader error: the previous value is served while younger than
    `H + CACHE_STALE_IF_ERROR`; failures are not cached, but the key enters a
    short cooldown during which the upstream is not called again.
  - Loader "not found" (`provider.ErrNotFound`): a negative entry is kept for
    `CACHE_NEGATIVE_TTL`.
- **Pre-warmer.** A background loop refreshes every stable provider's global
  set shortly before its soft TTL (at 80% of it), so global requests never wait
  for an upstream. With Redis it skips a refresh another replica already did.
  Experimental providers (Kick) are not pre-warmed: their unofficial upstreams
  are only called on demand.
- Redis is strictly an optimisation: store errors are logged (rate-limited)
  and the request falls through to the upstream.

### Kick (experimental): the channel document cache

Kick's only usable source, the undocumented `GET https://kick.com/emotes/{slug}`,
is keyed by **slug** and returns the channel (user id, slug, display name,
avatar) together with its Kick emotes (plus Kick's Global and Emojis groups,
which the `kick` provider's global set reads from the slug `kick`). The
`kick` provider implements `provider.Directory`, and the service caches each
directory document once, keyed `channel:kick:<slug>` (cache `channel_documents`,
1/16 of `CACHE_MEMORY_MB`, taken from the emote sets' share), under the
**channel-emote** policy: soft/hard TTL, stale-if-error and negative caching
(there is no separate long-lived identity source for Kick, so unknown slugs
are cached for `CACHE_NEGATIVE_TTL` like any not-found).

- `ResolveOn(kick, slug)` validates the slug (`^[a-z0-9_-]{1,40}$` after
  lower-casing; anything else is not found without an upstream call) and
  reads the user from the document.
- `Emotes` for a Kick channel reads the `kick` set from the same document
  (the channel scope carries the slug as `ChannelRef.Login`); every other
  provider is keyed by the Kick **user id** as usual: 7TV looks it up as its
  `KICK` connection, Twitch, BetterTTV and FrankerFaceZ answer `not_found`
  without a request. A cold `/v2/channels/kick/{slug}/emotes/kick,7tv` thus
  makes one Kick request, a warm one none.
- Kick reports no image formats or sizes: each emote has one image,
  `https://files.kick.com/emotes/{id}/fullsize`, scale 1, format `unknown`
  (the URL pattern is the one Kick's web client uses; it could not be checked
  from the development environment). The v2 selection keeps it under every
  `formats` preference; only `scales` and an explicit image `format` exclude
  it.
- The upstream client sends only its normal User-Agent and
  `Accept: application/json`, with at most 2 concurrent requests to
  `kick.com`. A challenge page, a 403 or a body that is not the expected JSON
  is an ordinary upstream failure (`unavailable`, or stale data while it
  lasts); it never affects other providers or v1.

## Pre-encoded responses

JSON is not marshalled per request.

- Each API version registers a `service.Encoder` that turns a provider's
  emotes into that version's JSON array **elements** (encoded emotes joined by
  commas, without brackets). When a set is loaded, every registered encoder
  runs once and the fragments are stored on the immutable `service.Set`,
  together with a content hash (over the fragments and the normalised emotes)
  and an index by emote code (for the image redirect endpoints). The v2
  fragment is the default view: one format per emote (the provider default:
  the format of the emote's first image with the wanted animation state),
  animated where available, dark Twitch images, every scale.
- The shared tier stores only the normalised emotes in a compact binary
  format; fragments, hash and index are rebuilt when a set is read from Redis.
- A response for several providers is the concatenation `[` + fragment₁ + `,`
  + fragment₂ + ... + `]` (v2 wraps it in its `channel`/`providers`/`emotes`
  object). When v2 query parameters select anything but the default view
  (`formats` preference or `all`, `theme`, `animated=false`, `scales`), the
  selected emotes are encoded once per distinct response and then cached like
  any other body. Explicit defaults (`animated=true`, `theme=dark`, every
  scale) canonicalise to the default view.
- Assembled bodies are kept in a bounded **response cache** keyed by the view,
  the scope and the content hashes and statuses of their sets. A key therefore
  never goes stale: when a set changes, the next request computes a new key and
  the old body ages out. Each cached response holds its body precompressed
  (identity, gzip, zstd) and a strong ETag derived from the content, identical
  across replicas.
- `apiutil.AppendString` encodes strings exactly like `encoding/json` (HTML
  escaping included), which keeps v1 byte-identical to 1.x.

The response cache is sized `CACHE_MEMORY_MB / 4`, clamped to 4-64 MiB, on
top of the set caches. The channel object of v2 channel routes and the
canonical v2 query parameters (`formats` in order, `scales`, `theme`,
`animated`) are part of the response cache key. v1 keys ignore provider statuses, since a v1 body depends
only on the data.

## Upstreams

| Provider | API | Notes |
|---|---|---|
| Twitch | Helix (`api.twitch.tv/helix`) | App access token via client credentials (`id.twitch.tv`), refreshed on expiry or `401`. Also resolves logins to user ids. |
| 7TV | v4 GraphQL (`7tv.io/v4/gql`) | Unauthenticated. Channel emotes are the active emote set of the user connected to the Twitch id (`TWITCH` connection) or the Kick user id (`KICK` connection). |
| BetterTTV | v3 (`api.betterttv.net/3`) | Channel emotes followed by shared emotes. |
| FrankerFaceZ | v1 (`api.frankerfacez.com/v1`) | Global emotes are FFZ's `default_sets` only. |
| Kick (experimental) | undocumented website endpoint (`kick.com/emotes/{slug}`) | No credentials. Channel lookup and channel emotes in one request; global emotes from the slug `kick`. Disabled with `KICK_ENABLED=false`. |

All upstream calls go through `internal/upstream`: per-attempt timeout
(`FETCHER_TIMEOUT`), 16 MiB body limit, one jittered retry for idempotent
requests on connection errors and 502/503/504, and metrics per host.
