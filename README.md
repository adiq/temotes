#  ![](https://emotes.adamcy.pl/v2/channels/adiq/emotes/7tv/Harambe/image?scale=1) tEmotes API

One HTTP API for Twitch chat emotes from **Twitch**, **7TV**, **BetterTTV** and
**FrankerFaceZ**: global emotes, a channel's emotes, channel lookup and an
image redirect, normalised into one format and cached in two tiers. v2 also
has [experimental Kick support](#kick-experimental).

- **Documentation and live demo:** <https://adiq.github.io/temotes/>
- **Public instance:** <https://emotes.adamcy.pl> (free to use; please keep
  within the rate limit and cache responses on your side)

You do not need to install anything to use the API. The rest of this README is
about the API's compatibility promises and about running your own instance.

Contents: [Quick examples](#quick-examples) ·
[v1 (deprecated)](#v1-deprecated-still-served-unchanged) · [Self-hosting](#self-hosting) ·
[Configuration](#configuration) · [Caching](#caching) ·
[Health checks](#health-checks) · [Metrics](#metrics) ·
[Upgrading from 1.x](#upgrading-from-1x) · [Development](#development) ·
[License](#license)

## Quick examples

Providers are addressed by name: `twitch`, `7tv`, `bttv`, `ffz`, or `all`.
Channels can be given as a Twitch login (`adiq`) or a numeric Twitch user id
(`717013`).

### v2

The current API. A self-describing format: every emote carries its id, flags
and images (scale, format, pixel size), and every list says what each
provider contributed. By default an emote lists one format (its provider's
default, animated where available) and one image per scale; `formats` is an
ordered preference (`formats=avif,webp`) or `all`, and `theme`, `animated` and
`scales` narrow the images further. `false` booleans are omitted. Errors are RFC 9457 `application/problem+json`. The
OpenAPI 3.1 document is served at `/v2/openapi.json` (and `/v2/openapi.yaml`)
and browsable on the [documentation site](https://adiq.github.io/temotes/).

```sh
# Providers (comma- or dot-separated, or "all")
curl https://emotes.adamcy.pl/v2/global/emotes/7tv,bttv

# A channel's emotes, preferring AVIF, then WebP, at scales 1 and 2
curl 'https://emotes.adamcy.pl/v2/channels/adiq/emotes/all?formats=avif,webp&scales=1,2'

# The channel itself
curl https://emotes.adamcy.pl/v2/channels/twitch/adiq

# Redirect (307) to one emote image
curl -I 'https://emotes.adamcy.pl/v2/channels/adiq/emotes/all/Bedge/image?scale=2'

# Provider names in canonical order
curl https://emotes.adamcy.pl/v2/providers
```

```json
{
  "channel": {"id": "717013", "login": "adiq", "display_name": "adiq", "avatar": "https://...", "platform": "twitch"},
  "providers": [{"name": "7tv", "status": "ok", "count": 42}, {"name": "bttv", "status": "not_found", "count": 0}],
  "emotes": [
    {"id": "01F6MXJD8R000F76KNAAV5HDGD", "code": "Bedge", "provider": "7tv",
     "images": [{"scale": 1, "format": "webp", "url": "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/1x.webp", "width": 32, "height": 32}, "..."]}
  ]
}
```

A provider's `status` is `ok`, `degraded` (stale data served because the
provider is failing), `not_found` (the provider does not know the channel) or
`unavailable` (it failed and nothing was cached). Lists with a degraded or
unavailable provider carry the header `X-Temotes-Degraded: true`.

#### Kick (experimental)

v2 can also serve Kick channels: the `kick` platform (channels by slug) and
the `kick` provider (Kick's own emotes). **Experimental:** it relies on an
undocumented Kick endpoint; it may break or be removed without notice and is
excluded from `all`. Ask for `kick` by name, or use `all-experimental`
(everything `all` has plus every experimental provider). Only 7TV and Kick's
own emotes exist for Kick channels (`twitch`, `bttv` and `ffz` report
`not_found`); a Kick emote has a single image (scale 1, format `unknown`).

```sh
curl https://emotes.adamcy.pl/v2/channels/kick/xqc
curl https://emotes.adamcy.pl/v2/channels/kick/xqc/emotes/kick,7tv
curl https://emotes.adamcy.pl/v2/global/emotes/kick
curl -I https://emotes.adamcy.pl/v2/channels/kick/xqc/emotes/kick/xqcL/image
```

`/v2/channels/{platform}/{channel}/emotes/{providers}` (and `.../{code}/image`)
work for `twitch` too and answer exactly like the platform-less routes, which
keep meaning Twitch. Operators can turn Kick off with `KICK_ENABLED=false`.

### v1 (deprecated)

The original API, still served with its exact paths and payloads but no new
features; new integrations should use v2 (see the
[migration table](https://adiq.github.io/temotes/#migrating-from-v1)).

```sh
# Global emotes of 7TV and BetterTTV (services joined with ".")
curl https://emotes.adamcy.pl/v1/global/emotes/7tv.bttv

# All emotes usable in a channel
curl https://emotes.adamcy.pl/v1/channel/adiq/emotes/all

# Twitch user lookup: {"id":717013,"login":"adiq","display_name":"adiq","avatar":"..."}
curl https://emotes.adamcy.pl/v1/channel/adiq/id

# Redirect to an emote image (size 1x, 2x, 3x or 4x; omitted = largest)
curl -I 'https://emotes.adamcy.pl/v1/channel/adiq/emotes/7tv/proxy?emote=Harambe&size=2x'
```

An emote in v1 looks like this (`provider`: 0 Twitch, 1 7TV, 2 BetterTTV,
3 FrankerFaceZ):

```json
{"provider":1,"code":"Bedge","urls":[{"size":"1x","url":"https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/1x.webp"}, "..."]}
```

Errors are `{"error":"<message>"}` with a matching HTTP status.

## v1 (deprecated, still served unchanged)

v1 is deprecated in favour of v2 but keeps working: `/v1` keeps the paths,
query parameters, status codes and JSON payloads of temotes 1.x, so existing
clients do not need changes. Its responses only gain the headers
`Deprecation: @1796515200` (RFC 9745; 2026-12-06) and
`Link: <https://adiq.github.io/temotes/#migrating-from-v1>; rel="deprecation"`.
No shutdown date has been decided. The test suite compares v1
responses byte for byte against recorded 1.x responses (`testdata/golden/v1`).

Deliberate differences:

- **7TV emote order** follows the 7TV v4 API (the order of the channel's
  active emote set) instead of the order of the v3 GraphQL API 1.x used.
- **FrankerFaceZ global emotes** contain only FFZ's default sets
  (`default_sets` of `/v1/set/global`), not every set the endpoint returns.
- **Empty global results** are `[]` instead of `null`.

## Self-hosting

You need a Twitch application for the Helix API: create one at
<https://dev.twitch.tv/console/apps> and note its client ID and secret.
Redis or Valkey is optional.

### Docker

Images are published for `linux/amd64` and `linux/arm64` as
`ghcr.io/adiq/temotes`.

Tags: `latest` (newest stable release), `2`, `2.x`, `2.x.y`, `v2.x.y` and
`sha-<commit>`. Pre-releases (e.g. `v2.1.0-rc.1`) only get their exact
version tags and `sha-<commit>`.

```sh
cp .env.example .env    # then set TWITCH_CLIENT_ID and TWITCH_CLIENT_SECRET
docker run -d --name temotes -p 5000:5000 --env-file .env ghcr.io/adiq/temotes:2
curl http://localhost:5000/readyz
```

The image is `gcr.io/distroless/static-debian12:nonroot` plus one static
binary: it runs as a non-root user, has CA certificates and time zone data,
and has **no shell, curl or wget**. See [Health checks](#health-checks).

### Docker Compose

[`compose.yaml`](compose.yaml) runs temotes with a Valkey instance configured
as a pure cache (memory limit, LRU eviction, no persistence):

```sh
cp .env.example .env    # set TWITCH_CLIENT_ID and TWITCH_CLIENT_SECRET
docker compose up -d            # pulls ghcr.io/adiq/temotes:latest, or builds it from this checkout if the pull fails
docker compose up -d --build    # always build from this checkout
```

Set `TEMOTES_IMAGE=ghcr.io/adiq/temotes:2` (or an exact version) in your shell
or in a `.env` next to `compose.yaml` to pin the image.

With more than one replica, use Redis/Valkey so the replicas share one cache
and one upstream refresh per entry.

### Binary

Build from a checkout (Go 1.26, see `go.mod`); the result is a static binary:

```sh
make build         # or: CGO_ENABLED=0 go build -trimpath -o temotes ./cmd/temotes
export TWITCH_CLIENT_ID=... TWITCH_CLIENT_SECRET=...
./temotes          # same as `./temotes serve`
```

Subcommands:

| Command | Purpose |
|---|---|
| `temotes` / `temotes serve` | Start the server. Stops gracefully on SIGTERM/SIGINT. |
| `temotes healthcheck [-url URL] [-timeout 4s]` | GET `http://127.0.0.1:<port of SERVER_ADDR>/readyz` (or `URL`); exit 0 on HTTP 200, 1 otherwise. |
| `temotes openapi [-format json\|yaml] [-o FILE]` | Print the v2 OpenAPI document (default JSON). Needs no configuration. |
| `temotes version` | Print version, commit, Go version and platform. |

## Configuration

All configuration comes from environment variables; [`.env.example`](.env.example)
lists them with their defaults. Durations are whole numbers of **seconds**.
Invalid values stop the server at startup with a message naming every
offending variable.

**Secrets from files:** every variable `FOO` may instead be given as
`FOO_FILE=/path/to/file`; the file's contents (whitespace-trimmed) are used.
If both `FOO` and `FOO_FILE` are set, `FOO` wins. An unreadable `FOO_FILE` is
a startup error.

| Variable | Default | Meaning |
|---|---|---|
| **Server** | | |
| `SERVER_ADDR` | `0.0.0.0:5000` | Public listener (`host:port`). |
| `PUBLIC_BASE_URL` | *(empty)* | Externally visible base URL (e.g. `https://emotes.example.com`), used in the OpenAPI `servers` list. |
| `METRICS_ADDR` | *(empty = disabled)* | Private listener for `/metrics` and `/debug/pprof/`. Must differ from `SERVER_ADDR`. Never expose it publicly. |
| `SHUTDOWN_TIMEOUT` | `15` | Grace period for in-flight requests on SIGTERM/SIGINT. |
| **Twitch** | | |
| `TWITCH_CLIENT_ID` | *(required)* | Twitch application client ID. |
| `TWITCH_CLIENT_SECRET` | *(required)* | Twitch application client secret. |
| **Upstreams** | | |
| `FETCHER_TIMEOUT` | `10` | Timeout of one request to an upstream provider (1.x default was 3). |
| `PROXY_MAX_AGE` | `86400` | `Cache-Control` max-age of the emote image redirect. |
| `KICK_ENABLED` | `true` | Serve the **experimental** Kick platform and provider in v2 (an undocumented Kick endpoint; may break without notice). `false`: they do not exist. |
| **Rate limiting** (per client IP, fixed window) | | |
| `RATE_LIMIT_ENABLED` | `true` | Turn the limiter on or off. |
| `RATE_LIMIT_MAX` | `10` | Requests allowed per window. |
| `RATE_LIMIT_TIME` | `10` | Window length. |
| `TRUSTED_PROXIES` | *(empty)* | Comma-separated CIDRs or IPs of reverse proxies allowed to set `CLIENT_IP_HEADER`. Empty: the header is ignored. |
| `CLIENT_IP_HEADER` | `CF-Connecting-IP` | Header carrying the real client IP (`CF-Connecting-IP`, `X-Real-IP`, `X-Forwarded-For`, ...). |
| **Shared cache (Redis / Valkey)** | | |
| `REDIS_ADDR` | *(empty = in-process cache only)* | `host:port` of Redis or Valkey, or a URL: `redis://[user:password@]host[:port][/db]` (`rediss://` for TLS). The variables below override the URL's parts. |
| `REDIS_USERNAME` | *(empty)* | ACL user name. |
| `REDIS_PASSWORD` | *(empty)* | Password. |
| `REDIS_DB` | `0` | Database number. |
| `REDIS_KEY_PREFIX` | `temotes:v2:` | Prefix of every key temotes writes. |
| **Cache** | | |
| `CACHE_MEMORY_MB` | `256` | Size budget of the in-process tier in MiB. |
| `CACHE_TTL_GLOBAL_EMOTES` | `900` | Soft TTL of global emotes. |
| `CACHE_TTL_CHANNEL_EMOTES` | `300` | Soft TTL of channel emotes. |
| `CACHE_TTL_TWITCH_IDENTIFIERS` | `604800` | Soft TTL of login → user id lookups. |
| `CACHE_HARD_TTL_FACTOR` | `6` | Hard TTL = soft TTL × this factor. |
| `CACHE_STALE_IF_ERROR` | `86400` | How long past the hard TTL stale data may still be served while upstreams keep failing. `0` disables. |
| `CACHE_NEGATIVE_TTL` | `120` | How long "channel not found" answers are cached. `0` disables. |
| **Logging** | | |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `LOG_FORMAT` | `json` | `json` or `text`. |

## Caching

Every response is built from cached **emote sets**: one provider's emotes for
one scope (the global emotes, or one channel). A request for `7tv.bttv` reads
two sets. Channel logins are resolved to Twitch user ids through a separate
cache.

- **Two tiers.** A hot in-process tier, bounded by `CACHE_MEMORY_MB` and
  evicting rarely used entries when full, answers almost every request.
  An optional Redis/Valkey tier (`REDIS_ADDR`) is shared by all replicas and
  survives restarts. Lookups go memory → Redis → upstream. Redis is only an
  optimisation: if it goes down, requests are still served from memory and
  upstreams (it must be reachable at startup, and `/readyz` reports it).
- **Soft and hard TTLs.** Before the soft TTL an entry is fresh. Between the
  soft TTL and the hard TTL (soft × `CACHE_HARD_TTL_FACTOR`) it is served
  immediately and refreshed in the background (**stale-while-revalidate**);
  with Redis, only one replica performs that refresh. After the hard TTL the
  request waits for upstream, and concurrent requests for the same entry share
  one upstream call. TTLs are shortened by up to 10% per entry so entries
  written together do not expire together.
- **Stale-if-error.** If an upstream fails, the last good value is served for
  up to `CACHE_STALE_IF_ERROR` past its hard TTL, and the failing upstream is
  not retried for a few seconds. Failures are never cached.
- **Negative caching.** "This channel does not exist on this provider" is
  remembered for `CACHE_NEGATIVE_TTL` and answered as an empty list.
- **Kick (experimental).** One Kick request returns a channel and its Kick
  emotes; that document is cached once per slug with the channel-emote TTLs
  and serves both the channel lookup and the `kick` set. Kick is only called
  on demand (never pre-warmed).
- **Pre-encoded responses.** When a set is loaded, its JSON for every API
  version is encoded once; requests only concatenate the encoded parts.

With the defaults, channel emotes are at most 5 minutes old under normal
operation, global emotes 15 minutes. More detail in
[docs/architecture.md](docs/architecture.md).

## Health checks

| Endpoint | Meaning |
|---|---|
| `GET /livez` | The process is up and serving HTTP. Use for liveness. |
| `GET /readyz` | The server is ready to take traffic. Use for readiness and load balancers. |

`/readyz` answers `503` while the server is shutting down and, when
`REDIS_ADDR` is set, when Redis/Valkey does not answer `PING` within 1 s.
Otherwise it answers `200`. It does not call the upstream emote APIs. Both
endpoints answer plain text `OK`, are never cached and are exempt from rate
limiting.

The image has no shell, curl or wget (1.x shipped curl and wget for health
checks). Use the built-in subcommand instead: `temotes healthcheck` requests
`http://127.0.0.1:<port of SERVER_ADDR>/readyz` and exits 0 if it answered
200, 1 otherwise. `-url` probes another URL, e.g. `/livez`.

Because `/readyz` includes the Redis/Valkey ping, a Valkey outage marks
temotes unhealthy although it keeps serving from memory and upstreams. To
probe liveness instead: `["CMD", "/temotes", "healthcheck", "-url", "http://127.0.0.1:5000/livez"]`.

- **Docker:** the image declares
  `HEALTHCHECK CMD ["/temotes", "healthcheck"]`; nothing to configure.
- **Docker Compose:** inherited from the image. If you override it,
  use the exec form, since there is no shell for `CMD-SHELL`:

  ```yaml
  healthcheck:
    test: ["CMD", "/temotes", "healthcheck"]   # was: curl -f http://localhost:5000/readyz
    interval: 30s
    timeout: 5s
    retries: 3
  ```

- **Kubernetes:** probe over HTTP; no exec needed.

  ```yaml
  livenessProbe:
    httpGet: { path: /livez, port: 5000 }
  readinessProbe:
    httpGet: { path: /readyz, port: 5000 }
  ```

  Note that every replica's readiness fails together while the shared
  Valkey/Redis is down, which takes all of them out of the Service.

## Metrics

Set `METRICS_ADDR` (e.g. `0.0.0.0:9090`) to start a second, private listener
with Prometheus metrics at `/metrics` and Go profiling at `/debug/pprof/`.
Keep that port on an internal network; it is never served on `SERVER_ADDR`.

Metrics are prefixed `temotes_`: HTTP requests, latency, response sizes and
requests in flight per route; upstream requests and latency per provider
host and status; cache lookups by result (`memory_hit`, `store_hit`, `miss`,
`stale`, `negative`), background refreshes and load times per cache;
`temotes_build_info`; plus the standard Go runtime and process metrics. The
full list is in [docs/operations.md](docs/operations.md#metrics).

## Upgrading from 1.x

- **Environment variables are backward compatible.** Every 1.x variable is
  still read with the same meaning and unit. New variables have defaults.
  Two behaviours are stricter: an invalid value (e.g. `RATE_LIMIT_MAX=abc`)
  or an unreadable `FOO_FILE` is now a startup error instead of being
  silently replaced by the default, and `FETCHER_TIMEOUT` defaults to 10
  instead of 3.
- **Set `TRUSTED_PROXIES` if you run behind Cloudflare or a proxy.** 1.x
  trusted `CF-Connecting-IP` from anyone; 2.x only from `TRUSTED_PROXIES`.
  Without it, all clients behind the proxy share one rate-limit bucket.
- **Redis is optional.** Without `REDIS_ADDR` the cache lives in process.
- **New key prefix.** 2.x writes only keys under `REDIS_KEY_PREFIX`
  (`temotes:v2:`) and never reads 1.x keys. They expire on their own, or you
  can delete them (for example with `FLUSHDB` on a database used only by
  temotes).
- **The image has no shell, curl or wget** and runs as a non-root user.
  Replace `curl`/`wget` health checks in your compose or stack files with
  `["CMD", "/temotes", "healthcheck"]` (or delete them; the image has one
  built in) **before** you pull 2.x, otherwise the container is reported
  unhealthy ([Health checks](#health-checks)).
- API behaviour changes are listed under [v1 (deprecated)](#v1-deprecated-still-served-unchanged).

## Development

Requires Go 1.26 (see `go.mod`). Docker is only needed for `make docker`.

```sh
make help       # list targets
make test       # go test -race ./...
make lint       # golangci-lint (pinned version, config in .golangci.yml)
make build      # ./temotes, built with the same flags as the image
make run        # go run with variables from .env
make openapi    # regenerate web/openapi/v2.yaml after changing the v2 API
make docker     # build the image locally
```

- Tests never call real upstreams. Recorded upstream responses live in
  `testdata/upstream/<provider>/`, recorded 1.x API responses in
  `testdata/golden/v1/`. Redis tests run against an in-process miniredis.
- CI runs gofmt, `go vet`, the tests with the race detector, golangci-lint,
  govulncheck, an OpenAPI drift check (`make openapi` must not change
  `web/openapi/v2.yaml`) and a Docker build.
- Architecture: [docs/architecture.md](docs/architecture.md).
  Operations: [docs/operations.md](docs/operations.md).
  Adding an emote provider: [docs/adding-a-provider.md](docs/adding-a-provider.md).
- Contributing: [CONTRIBUTING.md](CONTRIBUTING.md).
- The documentation site lives in `web/` and is published to GitHub Pages.

## License

[AGPL-3.0-or-later](LICENSE). If you run a modified version as a network
service, you must offer its source code to its users. Third-party licenses:
[LICENSE_OF_DEPENDENCIES.md](LICENSE_OF_DEPENDENCIES.md).
