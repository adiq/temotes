#  ![](https://emotes.adamcy.pl/v1/channel/adiq/emotes/7tv/proxy?emote=Harambe&size=1x) tEmotes API

One HTTP API for Twitch chat emotes from **Twitch**, **7TV**, **BetterTTV** and
**FrankerFaceZ**: global emotes, a channel's emotes, channel lookup and an
image redirect, normalised into one format and cached in two tiers.

- **Documentation and live demo:** <https://adiq.github.io/temotes/>
- **Public instance:** <https://emotes.adamcy.pl> (free to use; please keep
  within the rate limit and cache responses on your side)

You do not need to install anything to use the API. The rest of this README is
about the API's compatibility promises and about running your own instance.

Contents: [Quick examples](#quick-examples) ·
[v1 compatibility](#v1-compatibility) · [Self-hosting](#self-hosting) ·
[Configuration](#configuration) · [Caching](#caching) ·
[Behind Cloudflare or a reverse proxy](#behind-cloudflare-or-a-reverse-proxy) ·
[Health checks](#health-checks) · [Metrics](#metrics) ·
[Upgrading from 1.x](#upgrading-from-1x) · [Development](#development) ·
[License](#license)

## Quick examples

Providers are addressed by name: `twitch`, `7tv`, `bttv`, `ffz`, or `all`.
Channels can be given as a Twitch login (`adiq`) or a numeric Twitch user id
(`717013`).

### v1

The original API. Its paths and payloads are frozen.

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

### v2

A self-describing format: every emote carries all its image renditions
(scale, format, animation, theme, pixel size), and every list says what each
provider contributed. Errors are RFC 9457 `application/problem+json`. The
OpenAPI 3.1 document is served at `/v2/openapi.json` (and `/v2/openapi.yaml`)
and browsable on the [documentation site](https://adiq.github.io/temotes/).

```sh
# Providers (comma- or dot-separated, or "all")
curl https://emotes.adamcy.pl/v2/global/emotes/7tv,bttv

# A channel's emotes, keeping only WebP renditions at scales 1 and 2
curl 'https://emotes.adamcy.pl/v2/channels/adiq/emotes/all?formats=webp&scales=1,2'

# The channel itself
curl https://emotes.adamcy.pl/v2/channels/adiq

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
    {"id": "01F6MXJD8R000F76KNAAV5HDGD", "code": "Bedge", "provider": "7tv", "animated": false, "zero_width": false,
     "images": [{"scale": 1, "format": "webp", "animated": false, "url": "https://cdn.7tv.app/emote/01F6MXJD8R000F76KNAAV5HDGD/1x.webp", "width": 32, "height": 32}]}
  ]
}
```

A provider's `status` is `ok`, `degraded` (stale data served because the
provider is failing), `not_found` (the provider does not know the channel) or
`unavailable` (it failed and nothing was cached). Lists with a degraded or
unavailable provider carry the header `X-Temotes-Degraded: true`.

v2 is new in temotes 2.0; on the public instance it becomes available once
that instance runs 2.x.

## v1 compatibility

`/v1` keeps the paths, query parameters, status codes and JSON payloads of
temotes 1.x; existing clients do not need changes. The test suite compares v1
responses byte for byte against recorded 1.x responses (`testdata/golden/v1`).

Deliberate differences:

- **7TV emote order** follows the 7TV v4 API (the order of the channel's
  active emote set) instead of the order of the v3 GraphQL API 1.x used.
- **FrankerFaceZ global emotes** contain only FFZ's default sets
  (`default_sets` of `/v1/set/global`), not every set the endpoint returns.
- **Empty global results** are `[]` instead of `null`.
- **`/dashboard` was removed.** Use the Prometheus metrics on the private
  `METRICS_ADDR` listener instead ([Metrics](#metrics)). `DASHBOARD_LOGIN` and
  `DASHBOARD_PASSWORD` are ignored with a warning.

## Self-hosting

You need a Twitch application for the Helix API: create one at
<https://dev.twitch.tv/console/apps> and note its client ID and secret.
Redis or Valkey is optional.

### Docker

Images are published for `linux/amd64` and `linux/arm64`:

| Image | Notes |
|---|---|
| `ghcr.io/adiq/temotes` | Preferred name from 2.0 on. |
| `ghcr.io/adiq/temotes/temotes` | The name 1.x was published under. It receives the same images, so existing deployments keep updating. |

Tags: `latest` (newest stable release), `2`, `2.x`, `2.x.y`, `v2.x.y` and
`sha-<commit>`. Pre-releases (e.g. `v2.1.0-rc.1`) only get their exact
version tags and `sha-<commit>`.

If you run `ghcr.io/adiq/temotes/temotes:latest`, the 2.x release replaces 1.x
on your next pull. Read [Upgrading from 1.x](#upgrading-from-1x) first; in
particular, health checks that call `curl` or `wget` stop working.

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

### Docker Swarm with secrets

Every variable `FOO` can be read from a file named by `FOO_FILE`, which is how
Swarm and Kubernetes secrets are mounted:

```sh
printf %s "$TWITCH_CLIENT_ID"     | docker secret create twitch_client_id -
printf %s "$TWITCH_CLIENT_SECRET" | docker secret create twitch_client_secret -
```

```yaml
services:
  temotes:
    image: ghcr.io/adiq/temotes:2
    environment:
      TWITCH_CLIENT_ID_FILE: /run/secrets/twitch_client_id
      TWITCH_CLIENT_SECRET_FILE: /run/secrets/twitch_client_secret
      REDIS_ADDR: valkey:6379
    secrets: [twitch_client_id, twitch_client_secret]
    ports: ["5000:5000"]
    deploy:
      replicas: 2
  valkey:
    image: valkey/valkey:9-alpine
    command: ["valkey-server", "--maxmemory", "256mb", "--maxmemory-policy", "allkeys-lru", "--save", "", "--appendonly", "no"]
secrets:
  twitch_client_id:
    external: true
  twitch_client_secret:
    external: true
```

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
| **Rate limiting** (per client IP, fixed window) | | |
| `RATE_LIMIT_ENABLED` | `true` | Turn the limiter on or off. |
| `RATE_LIMIT_MAX` | `10` | Requests allowed per window. |
| `RATE_LIMIT_TIME` | `10` | Window length. |
| `TRUSTED_PROXIES` | *(empty)* | Comma-separated CIDRs or IPs of reverse proxies allowed to set `CLIENT_IP_HEADER`. Empty: the header is ignored. See [below](#behind-cloudflare-or-a-reverse-proxy). |
| `CLIENT_IP_HEADER` | `CF-Connecting-IP` | Header carrying the real client IP (`CF-Connecting-IP`, `X-Real-IP`, `X-Forwarded-For`, ...). |
| **Shared cache (Redis / Valkey)** | | |
| `REDIS_ADDR` | *(empty = in-process cache only)* | `host:port` of Redis or Valkey. |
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
| **Removed** | | |
| `DASHBOARD_LOGIN`, `DASHBOARD_PASSWORD` | | The 1.x dashboard is gone; these are ignored with a startup warning. |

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
- **Pre-encoded responses.** When a set is loaded, its JSON for every API
  version is encoded once; requests only concatenate the encoded parts.

With the defaults, channel emotes are at most 5 minutes old under normal
operation, global emotes 15 minutes. More detail in
[docs/architecture.md](docs/architecture.md).

## Behind Cloudflare or a reverse proxy

**Client IP.** Rate limiting is per client IP (IPv6 per /64). temotes honours
`CLIENT_IP_HEADER` **only** for requests whose TCP peer is in
`TRUSTED_PROXIES`; otherwise anyone could pick their own rate-limit bucket by
sending the header. Consequently, **without `TRUSTED_PROXIES` every client
behind the proxy shares the proxy's bucket** (the server logs a warning at
startup).

- Behind Cloudflare: `TRUSTED_PROXIES` = Cloudflare's IPv4 and IPv6 ranges from
  <https://www.cloudflare.com/ips/>, `CLIENT_IP_HEADER=CF-Connecting-IP`.
- Behind nginx/Traefik/Caddy on the same host or network: `TRUSTED_PROXIES` =
  that proxy's address or subnet (e.g. the Docker network `172.16.0.0/12`),
  `CLIENT_IP_HEADER=X-Forwarded-For` or `X-Real-IP`. `X-Forwarded-For` is
  read right to left, skipping trusted proxies.
- Both: list both the Cloudflare ranges and your proxy's address.

**Edge caching on Cloudflare.** Cloudflare does not cache JSON by default. A
Cache Rule makes it absorb most traffic for popular channels:

- *When incoming requests match:* `(starts_with(http.request.uri.path, "/v1/") or starts_with(http.request.uri.path, "/v2/"))`
  (add `and http.host eq "emotes.example.com"` if the zone serves other hosts)
- *Then:* **Eligible for cache**; Edge TTL: *Use cache-control header if
  present, use default Cloudflare caching behavior if not*; Browser TTL:
  *Respect origin*.

temotes sends `Cache-Control: public, max-age=<min(soft TTL, 60)>,
stale-while-revalidate=<min(soft TTL, 3600)>` on emote lists and channel
lookups, `max-age=5` on lists where a provider is degraded, `PROXY_MAX_AGE`
on image redirects, `max-age=min(CACHE_NEGATIVE_TTL, 60)` on "user not found"
and `no-store` on every other error, so edge copies expire within a minute.
Responses carry strong `ETag`s that are identical across replicas.

Do not cache `/livez`, `/readyz` or the metrics port (which must not be
reachable through the proxy at all).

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
temotes unhealthy although it keeps serving from memory and upstreams. Plain
Docker only reports that; Swarm replaces unhealthy tasks. If you would rather
keep temotes running through a Valkey outage under Swarm, probe liveness
instead: `["CMD", "/temotes", "healthcheck", "-url", "http://127.0.0.1:5000/livez"]`.

- **Docker:** the image declares
  `HEALTHCHECK CMD ["/temotes", "healthcheck"]`; nothing to configure.
- **Docker Compose / Swarm:** inherited from the image. If you override it,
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
- **The dashboard is gone.** Use [Metrics](#metrics).
- **The image has no shell, curl or wget** and runs as a non-root user.
  Replace `curl`/`wget` health checks in your compose or stack files with
  `["CMD", "/temotes", "healthcheck"]` (or delete them; the image has one
  built in) **before** you pull 2.x, otherwise the container is reported
  unhealthy and Swarm keeps restarting it ([Health checks](#health-checks)).
  The image is published under a new, shorter name as well as the old one
  ([Docker](#docker)).
- API behaviour changes are listed under [v1 compatibility](#v1-compatibility).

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
