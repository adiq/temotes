package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

type env map[string]string

func (e env) get(k string) string { return e[k] }

type files map[string]string

func (f files) read(p string) ([]byte, error) {
	if v, ok := f[p]; ok {
		return []byte(v), nil
	}
	return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
}

func base() env {
	return env{"TWITCH_CLIENT_ID": "cid", "TWITCH_CLIENT_SECRET": "csecret"}
}

func with(e env, kv ...string) env {
	out := env{}
	for k, v := range e {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func load(t *testing.T, e env, f files) (Config, error) {
	t.Helper()
	if f == nil {
		f = files{}
	}
	return Load(e.get, f.read)
}

func TestDefaults(t *testing.T) {
	c, err := load(t, base(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		ServerAddr:         "0.0.0.0:5000",
		ShutdownTimeout:    15 * time.Second,
		TwitchClientID:     "cid",
		TwitchClientSecret: "csecret",
		ProxyMaxAge:        86400 * time.Second,
		FetcherTimeout:     10 * time.Second,
		KickEnabled:        true,
		RateLimit:          RateLimit{Enabled: true, Max: 10, Window: 10 * time.Second},
		Redis:              Redis{KeyPrefix: "temotes:v2:"},
		Cache: Cache{
			MemoryBytes:          256 << 20,
			TTLGlobalEmotes:      900 * time.Second,
			TTLChannelEmotes:     300 * time.Second,
			TTLTwitchIdentifiers: 604800 * time.Second,
			HardTTLFactor:        6,
			StaleIfError:         86400 * time.Second,
			NegativeTTL:          120 * time.Second,
		},
		LogLevel:       "info",
		LogFormat:      "json",
		ClientIPHeader: "Cf-Connecting-Ip",
	}
	if len(c.Warnings) != 1 {
		t.Errorf("warnings %q", c.Warnings)
	}
	c.Warnings = nil
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("defaults mismatch\n got %#v\nwant %#v", c.Redacted(), want.Redacted())
	}
	if c.Redis.Enabled() {
		t.Error("redis enabled without REDIS_ADDR")
	}
	if got := c.Cache.HardTTL(c.Cache.TTLChannelEmotes); got != 30*time.Minute {
		t.Errorf("hard ttl = %v", got)
	}
}

// The shipped .env.example must parse and describe exactly the defaults.
func TestEnvExampleMatchesDefaults(t *testing.T) {
	e := base()
	names := map[string]bool{}
	for _, line := range strings.Split(EnvExample, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("bad line %q", line)
		}
		names[k] = true
		if v != "" {
			e[k] = v
		}
	}
	got, err := load(t, e, nil)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := load(t, base(), nil)
	if !reflect.DeepEqual(got, def) {
		t.Fatalf("EnvExample differs from defaults:\n%v\n%v", got, def)
	}
	for _, k := range []string{"SERVER_ADDR", "TWITCH_CLIENT_ID", "TWITCH_CLIENT_SECRET", "PROXY_MAX_AGE",
		"RATE_LIMIT_MAX", "RATE_LIMIT_TIME", "REDIS_ADDR", "REDIS_PASSWORD", "REDIS_DB",
		"CACHE_TTL_GLOBAL_EMOTES", "CACHE_TTL_CHANNEL_EMOTES", "CACHE_TTL_TWITCH_IDENTIFIERS",
		"FETCHER_TIMEOUT", "REDIS_USERNAME", "REDIS_KEY_PREFIX", "CACHE_MEMORY_MB", "CACHE_STALE_IF_ERROR",
		"CACHE_NEGATIVE_TTL", "CACHE_HARD_TTL_FACTOR", "METRICS_ADDR", "LOG_LEVEL", "LOG_FORMAT",
		"TRUSTED_PROXIES", "CLIENT_IP_HEADER", "RATE_LIMIT_ENABLED", "SHUTDOWN_TIMEOUT", "PUBLIC_BASE_URL", "KICK_ENABLED"} {
		if !names[k] {
			t.Errorf("EnvExample is missing %s", k)
		}
	}
}

func TestOverrides(t *testing.T) {
	c, err := load(t, with(base(),
		"SERVER_ADDR", ":8080",
		"PROXY_MAX_AGE", "60",
		"RATE_LIMIT_MAX", "5",
		"RATE_LIMIT_TIME", "30",
		"RATE_LIMIT_ENABLED", "false",
		"REDIS_ADDR", "redis:6379",
		"REDIS_USERNAME", "u",
		"REDIS_PASSWORD", "p",
		"REDIS_DB", "3",
		"REDIS_KEY_PREFIX", "x:",
		"CACHE_TTL_GLOBAL_EMOTES", "1",
		"CACHE_TTL_CHANNEL_EMOTES", "2",
		"CACHE_TTL_TWITCH_IDENTIFIERS", "3",
		"CACHE_HARD_TTL_FACTOR", "2",
		"CACHE_MEMORY_MB", "64",
		"CACHE_STALE_IF_ERROR", "0",
		"CACHE_NEGATIVE_TTL", "0",
		"FETCHER_TIMEOUT", "3",
		"METRICS_ADDR", "127.0.0.1:9090",
		"LOG_LEVEL", "DEBUG",
		"LOG_FORMAT", "text",
		"TRUSTED_PROXIES", " 10.0.0.0/8, 2001:db8::/32 ,192.168.1.7, 10.1.2.3/8",
		"CLIENT_IP_HEADER", "x-real-ip",
		"SHUTDOWN_TIMEOUT", "5",
		"PUBLIC_BASE_URL", "https://temotes.example.com/",
		"KICK_ENABLED", "false",
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.ServerAddr != ":8080" || c.ProxyMaxAge != time.Minute || c.RateLimit != (RateLimit{false, 5, 30 * time.Second}) {
		t.Errorf("server/ratelimit: %+v", c.Redacted())
	}
	if c.Redis != (Redis{Addr: "redis:6379", Username: "u", Password: "p", DB: 3, KeyPrefix: "x:"}) || !c.Redis.Enabled() {
		t.Errorf("redis: %+v", c.Redis)
	}
	if c.Cache.TTLGlobalEmotes != time.Second || c.Cache.TTLChannelEmotes != 2*time.Second ||
		c.Cache.TTLTwitchIdentifiers != 3*time.Second || c.Cache.HardTTL(c.Cache.TTLTwitchIdentifiers) != 6*time.Second ||
		c.Cache.MemoryBytes != 64<<20 || c.Cache.StaleIfError != 0 || c.Cache.NegativeTTL != 0 {
		t.Errorf("cache: %+v", c.Cache)
	}
	if c.FetcherTimeout != 3*time.Second || c.MetricsAddr != "127.0.0.1:9090" || c.LogLevel != "debug" ||
		c.LogFormat != "text" || c.ShutdownTimeout != 5*time.Second || c.PublicBaseURL != "https://temotes.example.com" || c.KickEnabled {
		t.Errorf("misc: %v", c)
	}
	wantP := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("192.168.1.7/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
	}
	if !reflect.DeepEqual(c.TrustedProxies, wantP) {
		t.Errorf("proxies %v", c.TrustedProxies)
	}
	if c.ClientIPHeader != "X-Real-Ip" {
		t.Errorf("header %q", c.ClientIPHeader)
	}
	if len(c.Warnings) != 0 {
		t.Errorf("unexpected warnings %q", c.Warnings)
	}
	// Defaults warn that the client IP header is not trusted.
	d, _ := load(t, base(), nil)
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "TRUSTED_PROXIES is empty") {
		t.Errorf("default warnings %q", d.Warnings)
	}
}

func TestFileSecrets(t *testing.T) {
	tests := []struct {
		name    string
		env     env
		files   files
		wantID  string
		wantErr string
	}{
		{
			name:   "file used when var empty, whitespace trimmed",
			env:    env{"TWITCH_CLIENT_ID_FILE": "/run/secrets/id", "TWITCH_CLIENT_SECRET_FILE": "/run/secrets/secret"},
			files:  files{"/run/secrets/id": "  file-id\n", "/run/secrets/secret": "s\n"},
			wantID: "file-id",
		},
		{
			name:   "var wins over file; unreadable file is not read",
			env:    env{"TWITCH_CLIENT_ID": "env-id", "TWITCH_CLIENT_ID_FILE": "/missing", "TWITCH_CLIENT_SECRET": "s"},
			wantID: "env-id",
		},
		{
			name:    "unreadable file is an error",
			env:     env{"TWITCH_CLIENT_ID_FILE": "/missing", "TWITCH_CLIENT_SECRET": "s"},
			wantErr: `TWITCH_CLIENT_ID_FILE: cannot read "/missing"`,
		},
		{
			name:    "numeric from file is validated",
			env:     with(base(), "RATE_LIMIT_MAX_FILE", "/rl"),
			files:   files{"/rl": "lots"},
			wantErr: `RATE_LIMIT_MAX: "lots" is not a whole number`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := load(t, tt.env, tt.files)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				var pe *fs.PathError
				if strings.Contains(tt.wantErr, "cannot read") && !errors.As(err, &pe) {
					t.Errorf("file error not wrapped: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.TwitchClientID != tt.wantID {
				t.Errorf("id = %q, want %q", c.TwitchClientID, tt.wantID)
			}
		})
	}
}

func TestErrorsAggregated(t *testing.T) {
	_, err := load(t, env{
		"RATE_LIMIT_MAX":        "ten",
		"RATE_LIMIT_TIME":       "0",
		"REDIS_DB":              "-1",
		"PROXY_MAX_AGE":         "1.5",
		"CACHE_MEMORY_MB":       "0",
		"CACHE_HARD_TTL_FACTOR": "x",
		"FETCHER_TIMEOUT":       "99999999999999999999",
		"RATE_LIMIT_ENABLED":    "maybe",
		"KICK_ENABLED":          "sometimes",
		"LOG_LEVEL":             "verbose",
		"LOG_FORMAT":            "xml",
		"TRUSTED_PROXIES":       "10.0.0.0/8,not-a-cidr",
		"CLIENT_IP_HEADER":      "bad header",
		"SERVER_ADDR":           "nonsense",
		"PUBLIC_BASE_URL":       "ftp://x",
		"REDIS_PASSWORD_FILE":   "/nope",
	}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{
		"TWITCH_CLIENT_ID is required",
		"TWITCH_CLIENT_SECRET is required",
		`RATE_LIMIT_MAX: "ten"`,
		"RATE_LIMIT_TIME: 0 seconds is out of range",
		"REDIS_DB: -1 is out of range",
		`PROXY_MAX_AGE: "1.5"`,
		"CACHE_MEMORY_MB: 0 is out of range",
		`CACHE_HARD_TTL_FACTOR: "x"`,
		`FETCHER_TIMEOUT: "99999999999999999999"`,
		`RATE_LIMIT_ENABLED: "maybe"`,
		`KICK_ENABLED: "sometimes"`,
		`LOG_LEVEL: "verbose"`,
		`LOG_FORMAT: "xml"`,
		`TRUSTED_PROXIES: "not-a-cidr"`,
		`CLIENT_IP_HEADER: "bad header"`,
		`SERVER_ADDR: "nonsense"`,
		`PUBLIC_BASE_URL: "ftp://x"`,
		`REDIS_PASSWORD_FILE: cannot read "/nope"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q", want)
		}
	}
	if t.Failed() {
		t.Log(err)
	}
}

func TestMetricsAddrMustDiffer(t *testing.T) {
	_, err := load(t, with(base(), "SERVER_ADDR", ":5000", "METRICS_ADDR", ":5000"), nil)
	if err == nil || !strings.Contains(err.Error(), "METRICS_ADDR must differ") {
		t.Fatalf("err = %v", err)
	}
}

func TestHardTTLOverflow(t *testing.T) {
	_, err := load(t, with(base(), "CACHE_TTL_GLOBAL_EMOTES", "9000000000", "CACHE_HARD_TTL_FACTOR", "1000"), nil)
	if err == nil || !strings.Contains(err.Error(), "overflows") {
		t.Fatalf("err = %v", err)
	}
}

func TestWarnings(t *testing.T) {
	c, err := load(t, with(base(), "DASHBOARD_LOGIN", "admin", "DASHBOARD_PASSWORD_FILE", "/x", "CLIENT_IP_HEADER", "X-Forwarded-For"), nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(c.Warnings, "\n")
	for _, want := range []string{"DASHBOARD_LOGIN is deprecated", "DASHBOARD_PASSWORD is deprecated", "CLIENT_IP_HEADER (X-Forwarded-For) is ignored"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings %q missing %q", c.Warnings, want)
		}
	}
}

func TestRedaction(t *testing.T) {
	c, err := load(t, with(base(),
		"TWITCH_CLIENT_SECRET", "topsecret-1",
		"REDIS_PASSWORD", "topsecret-2",
		"REDIS_ADDR", "redis://user:topsecret-3@redis:6379/0",
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("config", "config", c)
	outputs := map[string]string{
		"Redacted": fmt.Sprint(c.Redacted()),
		"%v":       fmt.Sprintf("%v", c),
		"%+v":      fmt.Sprintf("%+v", c),
		"%#v":      fmt.Sprintf("%#v", c),
		"slog":     logBuf.String(),
	}
	for name, out := range outputs {
		if strings.Contains(out, "topsecret") {
			t.Errorf("%s leaks a secret: %s", name, out)
		}
		if !strings.Contains(out, "<redacted>") {
			t.Errorf("%s does not mark redaction: %s", name, out)
		}
	}
	r := c.Redacted()
	if r["twitch_client_id"] != "cid" || r["rate_limit_max"] != 10 {
		t.Errorf("non-secret fields missing: %v", r)
	}
	if got := r["redis_addr"]; got != "redis:6379" { // URL credentials are split off at load time
		t.Errorf("redis_addr = %v", got)
	}
	empty, _ := load(t, base(), nil)
	if empty.Redacted()["redis_password"] != "" {
		t.Error("unset secret should render empty")
	}
}

func TestRedisAddrURL(t *testing.T) {
	base := map[string]string{"TWITCH_CLIENT_ID": "id", "TWITCH_CLIENT_SECRET": "secret"}
	load := func(extra map[string]string) (Config, error) {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		for k, v := range extra {
			env[k] = v
		}
		return Load(func(k string) string { return env[k] }, func(string) ([]byte, error) { return nil, errors.New("no file") })
	}

	c, err := load(map[string]string{"REDIS_ADDR": "redis://default:s3cr~et@valkey.railway.internal:6379/2"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Redis.Addr != "valkey.railway.internal:6379" || c.Redis.Username != "default" || c.Redis.Password != "s3cr~et" || c.Redis.DB != 2 || c.Redis.TLS {
		t.Fatalf("unexpected redis config: %+v", c.Redis.Addr)
	}

	c, err = load(map[string]string{"REDIS_ADDR": "rediss://h", "REDIS_USERNAME": "u", "REDIS_PASSWORD": "p", "REDIS_DB": "5"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Redis.Addr != "h:6379" || c.Redis.Username != "u" || c.Redis.Password != "p" || c.Redis.DB != 5 || !c.Redis.TLS {
		t.Fatalf("explicit variables must win and rediss must enable TLS")
	}

	c, err = load(map[string]string{"REDIS_ADDR": "[::1]:6379"})
	if err != nil || c.Redis.Addr != "[::1]:6379" {
		t.Fatalf("plain host:port must pass through: %v", err)
	}

	for _, bad := range []string{
		"redis://default:hunter2@valkey.railway.internal:6379:6379",
		"default:hunter2@host:6379",
		"http://hunter2@host",
		"justahost",
		"redis://u:hunter2@host/notanumber",
	} {
		_, err := load(map[string]string{"REDIS_ADDR": bad})
		if err == nil {
			t.Fatalf("%q: expected an error", bad)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("error leaks the password: %v", err)
		}
	}
}
