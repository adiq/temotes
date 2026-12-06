// Package config loads and validates the service configuration from the
// process environment. Loading is pure: the caller injects the environment
// lookup and file reader, so tests never touch the real process state.
//
// Every variable FOO may instead be supplied as FOO_FILE pointing at a file
// whose (whitespace-trimmed) contents are the value, for Docker Swarm / k8s
// secrets. FOO wins when both are set; an unreadable FOO_FILE is an error.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/netip"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Config is the validated service configuration. Load returns it by value;
// treat it as read-only after Load (slices are not defensively copied on
// every access, use the accessor methods if you need a private copy).
type Config struct {
	// ServerAddr is the public listener address (SERVER_ADDR).
	ServerAddr string
	// PublicBaseURL is the externally visible base URL without a trailing
	// slash, or "" when unset (PUBLIC_BASE_URL).
	PublicBaseURL string
	// MetricsAddr is the private listener for /metrics and pprof; "" means
	// disabled (METRICS_ADDR).
	MetricsAddr string
	// ShutdownTimeout bounds graceful shutdown (SHUTDOWN_TIMEOUT).
	ShutdownTimeout time.Duration

	// TwitchClientID / TwitchClientSecret are required Twitch Helix
	// application credentials.
	TwitchClientID     string
	TwitchClientSecret string

	// ProxyMaxAge is the Cache-Control max-age of proxy responses
	// (PROXY_MAX_AGE).
	ProxyMaxAge time.Duration
	// FetcherTimeout is the per-upstream-request timeout (FETCHER_TIMEOUT).
	FetcherTimeout time.Duration
	// KickEnabled registers the EXPERIMENTAL Kick platform and provider in
	// v2 (KICK_ENABLED, default true). When false they do not exist at all.
	KickEnabled bool

	RateLimit RateLimit
	Redis     Redis
	Cache     Cache

	// LogLevel is one of debug, info, warn, error (lower-cased).
	LogLevel string
	// LogFormat is json or text (lower-cased).
	LogFormat string

	// TrustedProxies are the peers allowed to set ClientIPHeader.
	TrustedProxies []netip.Prefix
	// ClientIPHeader is the canonicalised header carrying the real client
	// IP, honoured only when the direct peer is in TrustedProxies.
	ClientIPHeader string

	// Warnings are non-fatal problems (deprecated variables, ignored
	// settings) the caller should log at startup.
	Warnings []string
}

// RateLimit configures the per-client fixed-window limiter.
type RateLimit struct {
	Enabled bool          // RATE_LIMIT_ENABLED
	Max     int           // RATE_LIMIT_MAX requests ...
	Window  time.Duration // ... per RATE_LIMIT_TIME
}

// Redis configures the shared store. Addr == "" means "in-memory store
// only" (Enabled reports false).
type Redis struct {
	Addr      string
	Username  string
	Password  string
	DB        int
	KeyPrefix string
	// TLS is set by a rediss:// (or valkeys://) REDIS_ADDR.
	TLS bool
}

// Enabled reports whether a Redis/Valkey store is configured.
func (r Redis) Enabled() bool { return r.Addr != "" }

// Cache configures the two-tier cache. The TTL* values are SOFT TTLs: after
// them an entry is served stale while it is refreshed in the background.
// The hard TTL (entry deleted) is soft × HardTTLFactor.
type Cache struct {
	// MemoryBytes is the hot in-process tier budget (CACHE_MEMORY_MB).
	MemoryBytes int64

	TTLGlobalEmotes      time.Duration // CACHE_TTL_GLOBAL_EMOTES
	TTLChannelEmotes     time.Duration // CACHE_TTL_CHANNEL_EMOTES
	TTLTwitchIdentifiers time.Duration // CACHE_TTL_TWITCH_IDENTIFIERS

	// HardTTLFactor multiplies a soft TTL into a hard TTL.
	HardTTLFactor int
	// StaleIfError is how long an expired entry may still be served while
	// refreshing it keeps failing (CACHE_STALE_IF_ERROR); 0 disables.
	StaleIfError time.Duration
	// NegativeTTL is how long "not found" results are cached
	// (CACHE_NEGATIVE_TTL); 0 disables negative caching.
	NegativeTTL time.Duration
}

// HardTTL returns soft × HardTTLFactor. Load guarantees no overflow for the
// configured soft TTLs.
func (c Cache) HardTTL(soft time.Duration) time.Duration {
	return soft * time.Duration(c.HardTTLFactor)
}

// Defaults (exported so documentation and tests stay in one place).
const (
	DefaultServerAddr       = "0.0.0.0:5000"
	DefaultRedisKeyPrefix   = "temotes:v2:"
	DefaultClientIPHeader   = "CF-Connecting-IP"
	DefaultLogLevel         = "info"
	DefaultLogFormat        = "json"
	DefaultProxyMaxAge      = 86400 * time.Second
	DefaultRateLimitMax     = 10
	DefaultRateLimitWindow  = 10 * time.Second
	DefaultFetcherTimeout   = 10 * time.Second
	DefaultShutdownTimeout  = 15 * time.Second
	DefaultCacheMemoryMB    = 256
	DefaultTTLGlobal        = 900 * time.Second
	DefaultTTLChannel       = 300 * time.Second
	DefaultTTLTwitchIDs     = 604800 * time.Second
	DefaultHardTTLFactor    = 6
	DefaultStaleIfError     = 86400 * time.Second
	DefaultNegativeTTL      = 120 * time.Second
	maxSeconds              = math.MaxInt64 / int64(time.Second)
	maxCacheMemoryMB        = 1 << 20 // 1 TiB; anything above is a typo
	deprecatedDashboardNote = "is deprecated and ignored: the v1 dashboard was removed; use METRICS_ADDR for metrics"
)

// Load builds a Config from getenv (typically os.Getenv) and readFile
// (typically os.ReadFile). All problems are collected and returned together
// via errors.Join so an operator can fix everything in one pass.
func Load(getenv func(string) string, readFile func(string) ([]byte, error)) (Config, error) {
	l := &loader{getenv: getenv, readFile: readFile}
	var c Config

	c.ServerAddr = l.str("SERVER_ADDR", DefaultServerAddr)
	l.addr("SERVER_ADDR", c.ServerAddr)
	c.MetricsAddr = l.str("METRICS_ADDR", "")
	if c.MetricsAddr != "" {
		l.addr("METRICS_ADDR", c.MetricsAddr)
		if c.MetricsAddr == c.ServerAddr {
			l.errf("METRICS_ADDR must differ from SERVER_ADDR (metrics and pprof must never be served on the public listener)")
		}
	}
	c.PublicBaseURL = l.baseURL("PUBLIC_BASE_URL")
	c.ShutdownTimeout = l.seconds("SHUTDOWN_TIMEOUT", DefaultShutdownTimeout, 1)

	c.TwitchClientID = l.str("TWITCH_CLIENT_ID", "")
	c.TwitchClientSecret = l.str("TWITCH_CLIENT_SECRET", "")
	if c.TwitchClientID == "" && !l.failed["TWITCH_CLIENT_ID"] {
		l.errf("TWITCH_CLIENT_ID is required (or TWITCH_CLIENT_ID_FILE): create an application at https://dev.twitch.tv/console")
	}
	if c.TwitchClientSecret == "" && !l.failed["TWITCH_CLIENT_SECRET"] {
		l.errf("TWITCH_CLIENT_SECRET is required (or TWITCH_CLIENT_SECRET_FILE)")
	}

	c.ProxyMaxAge = l.seconds("PROXY_MAX_AGE", DefaultProxyMaxAge, 0)
	c.FetcherTimeout = l.seconds("FETCHER_TIMEOUT", DefaultFetcherTimeout, 1)
	c.KickEnabled = l.boolean("KICK_ENABLED", true)

	c.RateLimit.Enabled = l.boolean("RATE_LIMIT_ENABLED", true)
	c.RateLimit.Max = l.integer("RATE_LIMIT_MAX", DefaultRateLimitMax, 1, math.MaxInt32)
	c.RateLimit.Window = l.seconds("RATE_LIMIT_TIME", DefaultRateLimitWindow, 1)

	c.Redis.Addr = l.str("REDIS_ADDR", "")
	c.Redis.Username = l.str("REDIS_USERNAME", "")
	c.Redis.Password = l.str("REDIS_PASSWORD", "")
	c.Redis.DB = l.integer("REDIS_DB", 0, 0, math.MaxInt32)
	c.Redis.KeyPrefix = l.str("REDIS_KEY_PREFIX", DefaultRedisKeyPrefix)
	l.redisAddr(&c.Redis)

	mb := l.integer("CACHE_MEMORY_MB", DefaultCacheMemoryMB, 1, maxCacheMemoryMB)
	c.Cache.MemoryBytes = int64(mb) << 20
	c.Cache.HardTTLFactor = l.integer("CACHE_HARD_TTL_FACTOR", DefaultHardTTLFactor, 1, 1000)
	c.Cache.TTLGlobalEmotes = l.seconds("CACHE_TTL_GLOBAL_EMOTES", DefaultTTLGlobal, 1)
	c.Cache.TTLChannelEmotes = l.seconds("CACHE_TTL_CHANNEL_EMOTES", DefaultTTLChannel, 1)
	c.Cache.TTLTwitchIdentifiers = l.seconds("CACHE_TTL_TWITCH_IDENTIFIERS", DefaultTTLTwitchIDs, 1)
	c.Cache.StaleIfError = l.seconds("CACHE_STALE_IF_ERROR", DefaultStaleIfError, 0)
	c.Cache.NegativeTTL = l.seconds("CACHE_NEGATIVE_TTL", DefaultNegativeTTL, 0)
	for _, t := range []struct {
		name string
		soft time.Duration
	}{
		{"CACHE_TTL_GLOBAL_EMOTES", c.Cache.TTLGlobalEmotes},
		{"CACHE_TTL_CHANNEL_EMOTES", c.Cache.TTLChannelEmotes},
		{"CACHE_TTL_TWITCH_IDENTIFIERS", c.Cache.TTLTwitchIdentifiers},
	} {
		if c.Cache.HardTTLFactor > 0 && t.soft > time.Duration(math.MaxInt64/int64(c.Cache.HardTTLFactor)) {
			l.errf("%s × CACHE_HARD_TTL_FACTOR overflows; lower one of them", t.name)
		}
	}

	c.LogLevel = strings.ToLower(l.str("LOG_LEVEL", DefaultLogLevel))
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		l.errf("LOG_LEVEL: %q is not one of debug, info, warn, error", c.LogLevel)
	}
	c.LogFormat = strings.ToLower(l.str("LOG_FORMAT", DefaultLogFormat))
	switch c.LogFormat {
	case "json", "text":
	default:
		l.errf("LOG_FORMAT: %q is not one of json, text", c.LogFormat)
	}

	c.TrustedProxies = l.prefixes("TRUSTED_PROXIES")
	c.ClientIPHeader = l.header("CLIENT_IP_HEADER", l.raw("CLIENT_IP_HEADER"), DefaultClientIPHeader)
	if c.RateLimit.Enabled && len(c.TrustedProxies) == 0 {
		l.warnf("TRUSTED_PROXIES is empty: CLIENT_IP_HEADER (%s) is ignored and clients are rate-limited by their TCP peer address; behind Cloudflare or a reverse proxy set TRUSTED_PROXIES to its CIDRs, or all clients share one limit", c.ClientIPHeader)
	}

	for _, name := range []string{"DASHBOARD_LOGIN", "DASHBOARD_PASSWORD"} {
		if l.getenv(name) != "" || l.getenv(name+"_FILE") != "" {
			l.warnf("%s %s", name, deprecatedDashboardNote)
		}
	}

	c.Warnings = l.warns
	if len(l.errs) > 0 {
		return Config{}, fmt.Errorf("invalid configuration:\n%w", errors.Join(l.errs...))
	}
	return c, nil
}

// TrustedProxiesCopy returns a private copy of TrustedProxies.
func (c Config) TrustedProxiesCopy() []netip.Prefix {
	return append([]netip.Prefix(nil), c.TrustedProxies...)
}

const redacted = "<redacted>"

// Redacted returns every setting suitable for a startup log line. Secrets
// (Twitch client secret, Redis password, credentials embedded in
// REDIS_ADDR) are replaced by "<redacted>" when set and "" when unset.
func (c Config) Redacted() map[string]any {
	proxies := make([]string, len(c.TrustedProxies))
	for i, p := range c.TrustedProxies {
		proxies[i] = p.String()
	}
	return map[string]any{
		"server_addr":                  c.ServerAddr,
		"public_base_url":              c.PublicBaseURL,
		"metrics_addr":                 c.MetricsAddr,
		"shutdown_timeout":             c.ShutdownTimeout.String(),
		"twitch_client_id":             c.TwitchClientID,
		"twitch_client_secret":         secret(c.TwitchClientSecret),
		"proxy_max_age":                c.ProxyMaxAge.String(),
		"fetcher_timeout":              c.FetcherTimeout.String(),
		"kick_enabled":                 c.KickEnabled,
		"rate_limit_enabled":           c.RateLimit.Enabled,
		"rate_limit_max":               c.RateLimit.Max,
		"rate_limit_window":            c.RateLimit.Window.String(),
		"redis_addr":                   redactAddr(c.Redis.Addr),
		"redis_username":               c.Redis.Username,
		"redis_password":               secret(c.Redis.Password),
		"redis_db":                     c.Redis.DB,
		"redis_key_prefix":             c.Redis.KeyPrefix,
		"cache_memory_bytes":           c.Cache.MemoryBytes,
		"cache_ttl_global_emotes":      c.Cache.TTLGlobalEmotes.String(),
		"cache_ttl_channel_emotes":     c.Cache.TTLChannelEmotes.String(),
		"cache_ttl_twitch_identifiers": c.Cache.TTLTwitchIdentifiers.String(),
		"cache_hard_ttl_factor":        c.Cache.HardTTLFactor,
		"cache_stale_if_error":         c.Cache.StaleIfError.String(),
		"cache_negative_ttl":           c.Cache.NegativeTTL.String(),
		"log_level":                    c.LogLevel,
		"log_format":                   c.LogFormat,
		"trusted_proxies":              proxies,
		"client_ip_header":             c.ClientIPHeader,
	}
}

// LogValue makes slog render Config through Redacted, so logging a Config
// can never leak secrets.
func (c Config) LogValue() slog.Value {
	m := c.Redacted()
	attrs := make([]slog.Attr, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		attrs = append(attrs, slog.Any(k, m[k]))
	}
	return slog.GroupValue(attrs...)
}

// String renders the redacted view so fmt.Print(cfg) cannot leak secrets.
func (c Config) String() string { return fmt.Sprint(c.Redacted()) }

// GoString renders the redacted view for %#v as well.
func (c Config) GoString() string { return "config.Config" + c.String() }

func secret(s string) string {
	if s == "" {
		return ""
	}
	return redacted
}

// redactAddr strips a password from a URL-form address
// (redis://user:pass@host:6379/0); plain host:port is returned unchanged.
func redactAddr(addr string) string {
	if !strings.Contains(addr, "://") {
		return addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return redacted
	}
	if u.User != nil {
		if _, ok := u.User.Password(); ok {
			u.User = url.UserPassword(u.User.Username(), "xxxxx")
		}
	}
	return u.String()
}

type loader struct {
	getenv   func(string) string
	readFile func(string) ([]byte, error)
	errs     []error
	warns    []string
	failed   map[string]bool // variables whose _FILE could not be read
}

// redisAddr normalises REDIS_ADDR. It accepts host:port or a connection URL
// (redis://, rediss://, valkey://, valkeys://) such as hosting platforms
// hand out: redis://user:password@host:6379/0. Parts of the URL fill
// REDIS_USERNAME, REDIS_PASSWORD and REDIS_DB only where those are not set
// explicitly. Error messages never echo the value: it may hold a password.
func (l *loader) redisAddr(r *Redis) {
	if r.Addr == "" {
		return
	}
	if !strings.Contains(r.Addr, "://") {
		host, port, err := net.SplitHostPort(r.Addr)
		if err != nil || host == "" || port == "" || strings.Contains(r.Addr, "@") {
			l.errf("REDIS_ADDR: must be host:port or a redis:// URL")
			r.Addr = ""
		}
		return
	}
	u, err := url.Parse(r.Addr)
	r.Addr = ""
	if err != nil || u.Hostname() == "" || (strings.Contains(u.Hostname(), ":") && !strings.HasPrefix(u.Host, "[")) {
		l.errf("REDIS_ADDR: not a valid URL (expected redis://[user:password@]host[:port][/db])")
		return
	}
	switch strings.ToLower(u.Scheme) {
	case "redis", "valkey":
	case "rediss", "valkeys":
		r.TLS = true
	default:
		l.errf("REDIS_ADDR: unsupported URL scheme %q (use redis:// or rediss://)", u.Scheme)
		return
	}
	port := u.Port()
	if port == "" {
		port = "6379"
	}
	if u.User != nil {
		if r.Username == "" {
			r.Username = u.User.Username()
		}
		if pw, ok := u.User.Password(); ok && r.Password == "" {
			r.Password = pw
		}
	}
	if db := strings.Trim(u.Path, "/"); db != "" && l.raw("REDIS_DB") == "" {
		n, err := strconv.Atoi(db)
		if err != nil || n < 0 {
			l.errf("REDIS_ADDR: database in the URL path must be a whole number")
			return
		}
		r.DB = n
	}
	r.Addr = net.JoinHostPort(u.Hostname(), port)
}

func (l *loader) errf(format string, a ...any) { l.errs = append(l.errs, fmt.Errorf(format, a...)) }
func (l *loader) warnf(format string, a ...any) {
	l.warns = append(l.warns, fmt.Sprintf(format, a...))
}

// raw returns the trimmed value of name, falling back to name_FILE.
func (l *loader) raw(name string) string {
	if v := strings.TrimSpace(l.getenv(name)); v != "" {
		return v
	}
	path := strings.TrimSpace(l.getenv(name + "_FILE"))
	if path == "" {
		return ""
	}
	data, err := l.readFile(path)
	if err != nil {
		l.errf("%s_FILE: cannot read %q: %w", name, path, err)
		if l.failed == nil {
			l.failed = map[string]bool{}
		}
		l.failed[name] = true
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (l *loader) str(name, def string) string {
	if v := l.raw(name); v != "" {
		return v
	}
	return def
}

func (l *loader) integer(name string, def, minV, maxV int) int {
	v := l.raw(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		l.errf("%s: %q is not a whole number", name, v)
		return def
	}
	if n < minV || n > maxV {
		l.errf("%s: %d is out of range [%d, %d]", name, n, minV, maxV)
		return def
	}
	return n
}

// seconds parses a whole number of seconds (the v1 format) >= minV.
func (l *loader) seconds(name string, def time.Duration, minV int64) time.Duration {
	v := l.raw(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		l.errf("%s: %q is not a whole number of seconds", name, v)
		return def
	}
	if n < minV || n > maxSeconds {
		l.errf("%s: %d seconds is out of range [%d, %d]", name, n, minV, maxSeconds)
		return def
	}
	return time.Duration(n) * time.Second
}

func (l *loader) boolean(name string, def bool) bool {
	v := l.raw(name)
	if v == "" {
		return def
	}
	switch strings.ToLower(v) {
	case "1", "t", "true", "yes", "y", "on":
		return true
	case "0", "f", "false", "no", "n", "off":
		return false
	}
	l.errf("%s: %q is not a boolean (true/false)", name, v)
	return def
}

func (l *loader) addr(name, v string) {
	if _, port, err := net.SplitHostPort(v); err != nil {
		l.errf("%s: %q is not a host:port address: %v", name, v, err)
	} else if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		l.errf("%s: %q has an invalid port", name, v)
	}
}

func (l *loader) baseURL(name string) string {
	v := l.raw(name)
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		l.errf("%s: %q must be an absolute http(s) URL such as https://temotes.example.com", name, v)
		return ""
	}
	return strings.TrimRight(v, "/")
}

func (l *loader) prefixes(name string) []netip.Prefix {
	v := l.raw(name)
	if v == "" {
		return nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p.Masked())
			continue
		}
		// A bare address is accepted as a single-host prefix.
		if a, err := netip.ParseAddr(part); err == nil && a.Zone() == "" {
			a = a.Unmap()
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		l.errf("%s: %q is not a CIDR (e.g. 173.245.48.0/20) or IP address", name, part)
	}
	return out
}

func (l *loader) header(name, v, def string) string {
	if v == "" {
		v = def
	}
	for i := 0; i < len(v); i++ {
		if !isTokenChar(v[i]) {
			l.errf("%s: %q is not a valid HTTP header name", name, v)
			return def
		}
	}
	return textproto.CanonicalMIMEHeaderKey(v)
}

func isTokenChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}
