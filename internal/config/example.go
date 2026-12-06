package config

// EnvExample is the canonical .env.example: every variable Load understands
// with its default. Any variable FOO can instead be given as FOO_FILE (path
// to a file holding the value, e.g. a Docker secret); FOO wins if both are set.
const EnvExample = `# temotes configuration. Every variable FOO may instead be provided as
# FOO_FILE=/run/secrets/foo (Docker Swarm / Kubernetes secrets); the file's
# contents are trimmed. If both FOO and FOO_FILE are set, FOO wins.
# Durations are whole numbers of seconds.

# --- Server -----------------------------------------------------------------
SERVER_ADDR=0.0.0.0:5000
# Externally visible base URL, used in the OpenAPI "servers" list (optional).
PUBLIC_BASE_URL=
# Private listener for /metrics and /debug/pprof. Empty disables it. Never
# expose this port publicly.
METRICS_ADDR=
SHUTDOWN_TIMEOUT=15

# --- Twitch (required) -------------------------------------------------------
TWITCH_CLIENT_ID=
TWITCH_CLIENT_SECRET=

# --- Upstreams ---------------------------------------------------------------
# Per-request timeout for upstream providers (v1 default was 3).
FETCHER_TIMEOUT=10
# Cache-Control max-age of the emote proxy endpoint.
PROXY_MAX_AGE=86400
# EXPERIMENTAL Kick support in v2 (platform "kick", provider "kick"). It
# relies on an undocumented Kick website endpoint that may break or be
# removed without notice. false = Kick is not registered at all.
KICK_ENABLED=true

# --- Rate limiting (per client IP, fixed window) ----------------------------
RATE_LIMIT_ENABLED=true
RATE_LIMIT_MAX=10
RATE_LIMIT_TIME=10
# Comma-separated CIDRs (or IPs) of reverse proxies allowed to set
# CLIENT_IP_HEADER. Empty = the header is ignored and the TCP peer address
# identifies the client. Behind Cloudflare, list Cloudflare's ranges
# (https://www.cloudflare.com/ips/).
TRUSTED_PROXIES=
CLIENT_IP_HEADER=CF-Connecting-IP

# --- Shared store (Redis / Valkey) -------------------------------------------
# Empty REDIS_ADDR = in-memory cache only (single instance). Either host:port
# or a URL: redis://[user:password@]host[:port][/db] (rediss:// for TLS).
# REDIS_USERNAME, REDIS_PASSWORD and REDIS_DB override the URL's parts.
REDIS_ADDR=
REDIS_USERNAME=
REDIS_PASSWORD=
REDIS_DB=0
REDIS_KEY_PREFIX=temotes:v2:

# --- Cache -------------------------------------------------------------------
# In-process hot tier budget in MiB.
CACHE_MEMORY_MB=256
# Soft TTLs: after these an entry is served stale and refreshed in the
# background. Entries are deleted after soft TTL x CACHE_HARD_TTL_FACTOR.
CACHE_TTL_GLOBAL_EMOTES=900
CACHE_TTL_CHANNEL_EMOTES=300
CACHE_TTL_TWITCH_IDENTIFIERS=604800
CACHE_HARD_TTL_FACTOR=6
# How long stale data may still be served while upstreams keep failing.
CACHE_STALE_IF_ERROR=86400
# How long "channel not found" answers are cached (0 disables).
CACHE_NEGATIVE_TTL=120

# --- Logging -----------------------------------------------------------------
# debug | info | warn | error
LOG_LEVEL=info
# json | text
LOG_FORMAT=json

# Removed in v2 (accepted and ignored with a warning):
# DASHBOARD_LOGIN, DASHBOARD_PASSWORD
`
