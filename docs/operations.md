# Operating temotes

This page is for people running their own instance. Configuration variables
are listed in the [README](../README.md#configuration) and in
[`.env.example`](../.env.example).

## Deployment topologies

**Single instance, no Redis.** One container, `REDIS_ADDR` empty. All caching
is in process. Simplest option and enough for most self-hosted instances. A
restart starts with a cold cache: global emotes are re-fetched immediately by
the pre-warmer, channel emotes on first request.

**Single instance + Valkey/Redis** ([`compose.yaml`](../compose.yaml)). The
shared tier survives restarts and deploys of temotes, so a new container
serves warm data at once and does not hit upstream APIs for every channel
again.

**Several replicas + Valkey/Redis.** Put any number of replicas behind a load
balancer and point them at the same `REDIS_ADDR` (and the same
`REDIS_KEY_PREFIX`). Replicas share cached sets, and a background refresh of
one entry is done by one replica at a time (a short-lived lock in Redis).
Each replica still keeps its own in-process tier and its own rate limiter:
the effective limit for one client is `RATE_LIMIT_MAX` per replica it reaches.

**Behind Cloudflare.** See the README section
[Behind Cloudflare or a reverse proxy](../README.md#behind-cloudflare-or-a-reverse-proxy):
set `TRUSTED_PROXIES`, and add a Cache Rule so the edge caches JSON.

## Sizing the in-process tier

`CACHE_MEMORY_MB` (default 256) is a budget for cached data, not a limit on the
process. It is split as follows: 7/8 for emote sets, 1/16 each for the two
user lookup caches (by login and by id), with a floor of 16 MiB. A separate
cache of fully assembled, precompressed responses gets another
`CACHE_MEMORY_MB / 4`, clamped to 4-64 MiB.
The weights are estimates of resident size (emote structs, strings, and the
pre-encoded JSON of every API version), so actual heap use is in the same
range but not exact. Leave headroom above `CACHE_MEMORY_MB` plus the response
cache for the Go runtime and in-flight requests, and check
`process_resident_memory_bytes` under real traffic before setting a tight
container memory limit.

A set's size grows with its emote count: every emote carries several image
URLs, and the set is held both decoded and pre-encoded for each API version.
When the budget is full, the least useful sets are evicted and come back from
Redis (or upstream) on their next request.

Watch `temotes_cache_lookups_total{cache="emote_sets"}`: a growing share of
`miss` and `store_hit` relative to `memory_hit` means the hot tier is too
small for your traffic.

## Valkey / Redis

temotes uses only `GET`, `SET` with `PX`/`NX`, `DEL`, `EVALSHA`/`EVAL` and
`PING`, so Redis 6 or newer and any Valkey version work. The
store is an optimisation: if it is unreachable at runtime, requests are served
from memory and upstreams and the errors are logged (rate-limited), but
`/readyz` answers 503 until it is back. It must be reachable (answer `PING`
within 5 s) at startup.

Recommended settings for a dedicated cache instance:

```text
maxmemory 256mb               # whatever you can spare
maxmemory-policy allkeys-lru  # it is a cache: evict anything when full
save ""                       # no RDB snapshots
appendonly no                 # no AOF
```

Every key temotes writes has a TTL: hard TTL + `CACHE_STALE_IF_ERROR`, which
with the defaults is about a day for emote sets and 43 days for login/id
lookups, and `CACHE_NEGATIVE_TTL` for "not found" entries. Values larger than 1 KiB are
zstd-compressed. If you share an instance with other applications, give
temotes its own database (`REDIS_DB`) or prefix (`REDIS_KEY_PREFIX`) and use
`volatile-lru` instead, so other data without a TTL is never evicted.

Keys look like `temotes:v2:set:7tv:global`, `temotes:v2:set:bttv:twitch:717013`,
`temotes:v2:user:login:adiq` and `temotes:v2:lock:...`. Keys from temotes 1.x
are never read and can be deleted.

TLS (`rediss://`) is not configurable through the environment at the moment.

## Metrics

Enabled by `METRICS_ADDR` (e.g. `0.0.0.0:9090`); served at `/metrics` on that
private listener only, together with `/debug/pprof/`. Prometheus scrape
config:

```yaml
scrape_configs:
  - job_name: temotes
    static_configs:
      - targets: ["temotes:9090"]
```

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `temotes_http_requests_total` | counter | `route`, `method`, `code` | Requests served. `route` is the route pattern (never the raw path), `code` the status class (`2xx`, `4xx`, ...). |
| `temotes_http_request_duration_seconds` | histogram | `route`, `method` | Request latency. |
| `temotes_http_requests_in_flight` | gauge | | Requests being served. |
| `temotes_http_response_size_bytes` | histogram | `route` | Response body bytes as sent (after compression). |
| `temotes_upstream_requests_total` | counter | `host`, `status` | Requests to upstream APIs; `status` is the HTTP code or `timeout`, `canceled`, `error`. Retries count separately. |
| `temotes_upstream_request_duration_seconds` | histogram | `host` | Upstream latency. |
| `temotes_cache_lookups_total` | counter | `cache`, `result` | Cache lookups. `cache` is `emote_sets`, `twitch_users` or `channel_documents` (Kick channels, experimental); `result` is `memory_hit`, `store_hit`, `miss`, `stale` or `negative`. |
| `temotes_cache_refreshes_total` | counter | `cache`, `result` | Background refreshes, `ok` or `fail`. |
| `temotes_cache_load_duration_seconds` | histogram | `cache`, `result` | Time to load an entry from upstream, `ok` or `fail`. |
| `temotes_build_info` | gauge | `version`, `revision`, `goversion` | Always 1. |
| `go_*`, `process_*` | | | Go runtime and process metrics. |

Useful queries:

```promql
# Share of requests answered from the in-process tier
sum(rate(temotes_cache_lookups_total{cache="emote_sets",result="memory_hit"}[5m]))
  / sum(rate(temotes_cache_lookups_total{cache="emote_sets"}[5m]))

# Upstream error rate per host
sum by (host) (rate(temotes_upstream_requests_total{status!~"2.."}[5m]))
  / sum by (host) (rate(temotes_upstream_requests_total[5m]))

# p99 latency per route
histogram_quantile(0.99, sum by (le, route) (rate(temotes_http_request_duration_seconds_bucket[5m])))
```

## Logs

One JSON line per request at `info` (method, route, path, status, bytes,
duration, client IP; `error` level for 5xx), plus startup configuration with
secrets redacted and warnings about deprecated or risky settings. Use
`LOG_FORMAT=text` for humans and `LOG_LEVEL=warn` to drop access logs.

## Troubleshooting

**Startup fails with `invalid configuration:`.** Every problem is listed, one
per line. Common ones: missing `TWITCH_CLIENT_ID`/`TWITCH_CLIENT_SECRET`, a
non-numeric duration (durations are plain seconds: `300`, not `5m`), a
`FOO_FILE` that cannot be read, `METRICS_ADDR` equal to `SERVER_ADDR`.

**Startup fails connecting to Redis.** The store must be reachable at startup.
Check `REDIS_ADDR` (`host:port`, no `redis://` scheme), credentials and
network. Leave `REDIS_ADDR` empty to run without it.

**Every client gets 429 at once.** You are behind a proxy without
`TRUSTED_PROXIES`, so all clients share the proxy's bucket. The startup log
contains a warning about it.

**Twitch emotes or channel lookups fail, other providers work.** The Twitch
credentials are wrong or the application was deleted. The upstream metric
shows `host="id.twitch.tv"` or `host="api.twitch.tv"` with status `400`/`401`/`403`.

**One provider is down.** Requests keep working: stale data is served for up
to `CACHE_STALE_IF_ERROR`. Look at `temotes_upstream_requests_total` for that
host. In v2 the affected provider shows `"status": "degraded"` (stale data)
or `"unavailable"` (nothing cached) and the response carries
`X-Temotes-Degraded: true`. v1 has no such field: it serves the stale emotes,
or omits the provider's emotes when nothing is cached. Both versions send
`max-age=5` on such responses so CDNs do not keep them.

**Kick (experimental) fails, everything else works.** Kick is read from an
undocumented website endpoint that may change, block automated clients or
disappear. Look for `host="kick.com"` with status `403` or `error` (a
challenge page that is not JSON) in `temotes_upstream_requests_total`. Only
the `kick` provider and the `kick` platform are affected (known channels are
served stale for up to `CACHE_STALE_IF_ERROR`); set `KICK_ENABLED=false` to
remove Kick entirely.

**Container reported unhealthy.** `docker inspect --format '{{json .State.Health}}' temotes`
shows the output of `temotes healthcheck`. Two common causes: Redis/Valkey is
unreachable (`/readyz` answered 503; see the server log), or the probe targets
the wrong address. It requests `/readyz` on `127.0.0.1` when the host part of
`SERVER_ADDR` is empty or a wildcard (`0.0.0.0`, `::`), otherwise on that host,
at the port of `SERVER_ADDR`. Pass `-url` to probe anything else.

**Profiling.** With `METRICS_ADDR` set:
`go tool pprof http://<metrics-host>:9090/debug/pprof/heap` (or `profile`,
`goroutine`, ...).
