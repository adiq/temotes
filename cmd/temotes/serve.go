package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/adiq/temotes/internal/config"
	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpapi"
	"github.com/adiq/temotes/internal/httpx"
	"github.com/adiq/temotes/internal/obs"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/provider/bttv"
	"github.com/adiq/temotes/internal/provider/ffz"
	"github.com/adiq/temotes/internal/provider/kick"
	"github.com/adiq/temotes/internal/provider/seventv"
	"github.com/adiq/temotes/internal/provider/twitch"
	"github.com/adiq/temotes/internal/service"
	"github.com/adiq/temotes/internal/store"
	"github.com/adiq/temotes/internal/store/redis"
	"github.com/adiq/temotes/internal/upstream"
)

// serveHooks lets tests point the providers at fake upstreams and learn
// the bound addresses. Zero values mean production behaviour.
type serveHooks struct {
	helixURL, tokenURL, sevenTVURL, bttvURL, ffzURL, kickURL string
	// ready is called once both listeners are bound.
	ready func(publicAddr, metricsAddr string)
}

// Server timeouts. Responses are small and precomputed; WriteTimeout only
// guards against stuck clients.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 120 * time.Second
	maxHeaderBytes    = 32 << 10
	storeStartTimeout = 5 * time.Second
	// responseCacheMax bounds the assembled-response cache.
	responseCacheMax = 64 << 20
)

// Per-host concurrency limits for upstream requests.
var hostLimits = map[string]int{
	"api.twitch.tv":        32,
	"id.twitch.tv":         4,
	"7tv.io":               16,
	"api.betterttv.net":    16,
	"api.frankerfacez.com": 16,
	// Kick (experimental) is an undocumented website endpoint: be gentle.
	"kick.com": 2,
}

func serve(ctx context.Context, e env) int {
	cfg, err := config.Load(e.getenv, e.readFile)
	if err != nil {
		fmt.Fprintf(e.stderr, "temotes: %v\n", err)
		return 2
	}
	log, err := obs.NewLogger(cfg.LogLevel, cfg.LogFormat, e.stderr)
	if err != nil {
		fmt.Fprintf(e.stderr, "temotes: %v\n", err)
		return 2
	}
	v, r := buildInfo()
	log.Info("starting temotes", "version", v, "revision", orUnknown(r), "config", cfg)
	for _, w := range cfg.Warnings {
		log.Warn("configuration warning", "warning", w)
	}
	if err := runServer(ctx, cfg, log, e.hooks, v, r); err != nil {
		log.Error("temotes stopped with an error", "err", err)
		return 1
	}
	log.Info("temotes stopped")
	return 0
}

func runServer(ctx context.Context, cfg config.Config, log *slog.Logger, hooks serveHooks, version, revision string) (err error) {
	metrics, err := obs.NewMetrics(obs.BuildInfo{Version: version, Revision: revision})
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}

	// Shared tier. Without Redis the cache runs in process only: an
	// in-process store behind the (bounded) hot tier would only keep a
	// second, unbounded copy of the same data.
	var st store.Store
	if cfg.Redis.Enabled() {
		rs, err := redis.New(redis.Config{
			Addr:      cfg.Redis.Addr,
			Username:  cfg.Redis.Username,
			Password:  cfg.Redis.Password,
			DB:        cfg.Redis.DB,
			KeyPrefix: cfg.Redis.KeyPrefix,
			TLS:       redisTLS(cfg.Redis.TLS),
		})
		if err != nil {
			return fmt.Errorf("redis/valkey at %s is unreachable: %w", cfg.Redacted()["redis_addr"], err)
		}
		defer func() { _ = rs.Close() }()
		pctx, cancel := context.WithTimeout(ctx, storeStartTimeout)
		err = rs.Ping(pctx)
		cancel()
		if err != nil {
			return fmt.Errorf("redis/valkey at %s does not answer PING: %w", cfg.Redacted()["redis_addr"], err)
		}
		st = rs
		log.Info("shared cache tier: redis/valkey", "addr", cfg.Redacted()["redis_addr"])
	} else {
		log.Info("shared cache tier: none (REDIS_ADDR unset); caching in process only")
	}

	opts := []upstream.Option{
		upstream.WithTimeout(cfg.FetcherTimeout),
		upstream.WithObserver(upstreamMetrics{metrics}),
		upstream.WithDefaultHostLimit(32),
	}
	for h, n := range hostLimits {
		opts = append(opts, upstream.WithHostLimit(h, n))
	}
	client := upstream.New(opts...)

	reg, users, err := newProviders(client, cfg, hooks)
	if err != nil {
		return err
	}
	svc, err := service.New(service.Options{
		Registry: reg,
		Resolve:  resolver(users),
		Encoders: httpapi.Encoders(),
		Cache:    cfg.Cache,
		Store:    st,
		Metrics:  metrics,
		Logger:   log,
	})
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()

	comp, err := httpx.NewCompressor(httpx.CompressOptions{})
	if err != nil {
		return err
	}
	rc, err := service.NewResponseCache(uint64(min(int64(responseCacheMax), max(cfg.Cache.MemoryBytes/4, 4<<20))), comp.Precompress)
	if err != nil {
		return err
	}
	defer rc.Close()

	ready := &readiness{store: st}
	handler, err := httpapi.New(httpapi.Options{
		Config:     cfg,
		Service:    svc,
		Responses:  rc,
		Compressor: comp,
		Store:      ready,
		Metrics:    metrics,
		Logger:     log,
		Version:    version,
	})
	if err != nil {
		return err
	}

	errLog := slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	public := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          errLog,
	}
	pl, err := net.Listen("tcp", cfg.ServerAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ServerAddr, err)
	}
	var private *http.Server
	var ml net.Listener
	if cfg.MetricsAddr != "" {
		if ml, err = net.Listen("tcp", cfg.MetricsAddr); err != nil {
			_ = pl.Close()
			return fmt.Errorf("listen on %s: %w", cfg.MetricsAddr, err)
		}
		private = &http.Server{
			Handler:           obs.DebugMux(metrics),
			ReadHeaderTimeout: readHeaderTimeout,
			IdleTimeout:       idleTimeout,
			ErrorLog:          errLog,
			// No WriteTimeout: pprof profiles stream for their duration.
		}
	}

	serveErr := make(chan error, 2)
	go func() { serveErr <- public.Serve(pl) }()
	log.Info("listening", "addr", pl.Addr().String())
	metricsAddr := ""
	if private != nil {
		metricsAddr = ml.Addr().String()
		go func() { serveErr <- private.Serve(ml) }()
		log.Info("metrics and pprof listening", "addr", metricsAddr)
	}
	svc.StartWarmer(service.WarmOptions{})
	if hooks.ready != nil {
		hooks.ready(pl.Addr().String(), metricsAddr)
	}

	var runErr error
	select {
	case <-ctx.Done():
		log.Info("shutting down", "timeout", cfg.ShutdownTimeout.String())
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = fmt.Errorf("server: %w", err)
		}
	}

	// Graceful shutdown: report not-ready, stop accepting, let in-flight
	// requests finish within ShutdownTimeout.
	ready.draining.Store(true)
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
	defer cancel()
	svc.StopWarmer()
	if err := public.Shutdown(sctx); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("shutdown: %w", err))
		_ = public.Close()
	}
	if private != nil {
		if err := private.Shutdown(sctx); err != nil {
			_ = private.Close()
		}
	}
	return runErr
}

func newProviders(c *upstream.Client, cfg config.Config, hooks serveHooks) (*provider.Registry, *twitch.UserResolver, error) {
	helix, err := twitch.NewHelix(c, twitch.Config{
		ClientID:     cfg.TwitchClientID,
		ClientSecret: cfg.TwitchClientSecret,
		HelixURL:     hooks.helixURL,
		TokenURL:     hooks.tokenURL,
	})
	if err != nil {
		return nil, nil, err
	}
	var (
		sevenOpts []seventv.Option
		bttvOpts  []bttv.Option
		ffzOpts   []ffz.Option
		kickOpts  []kick.Option
	)
	if hooks.sevenTVURL != "" {
		sevenOpts = append(sevenOpts, seventv.WithEndpoint(hooks.sevenTVURL))
	}
	if hooks.bttvURL != "" {
		bttvOpts = append(bttvOpts, bttv.WithBaseURL(hooks.bttvURL))
	}
	if hooks.ffzURL != "" {
		ffzOpts = append(ffzOpts, ffz.WithBaseURL(hooks.ffzURL))
	}
	if hooks.kickURL != "" {
		kickOpts = append(kickOpts, kick.WithBaseURL(hooks.kickURL))
	}
	// Registration order is the canonical order; "all" is the stable
	// providers, experimental ones come last.
	regs := []provider.Registration{
		{Provider: twitch.NewProvider(helix)},
		{Provider: seventv.New(c, sevenOpts...)},
		{Provider: bttv.New(c, bttvOpts...)},
		{Provider: ffz.New(c, ffzOpts...)},
	}
	if cfg.KickEnabled {
		regs = append(regs, provider.Registration{Provider: kick.New(c, kickOpts...), Experimental: true})
	}
	reg, err := provider.NewRegistryOf(regs...)
	if err != nil {
		return nil, nil, err
	}
	return reg, twitch.NewUserResolver(helix), nil
}

// resolver adapts the Twitch user resolver to the service.
func resolver(r *twitch.UserResolver) func(context.Context, string) (service.User, error) {
	return func(ctx context.Context, s string) (service.User, error) {
		u, err := r.User(ctx, s)
		if err != nil {
			return service.User{}, err
		}
		return service.User{Platform: emote.PlatformTwitch, ID: u.ID, Login: u.Login, DisplayName: u.DisplayName, Avatar: u.Avatar}, nil
	}
}

// upstreamMetrics adapts *obs.Metrics to upstream.Observer.
type upstreamMetrics struct{ m *obs.Metrics }

func (u upstreamMetrics) ObserveRequest(host string, status int, dur time.Duration, err error) {
	u.m.ObserveUpstream(host, status, dur, err)
}

// readiness fails while draining (so load balancers stop routing before
// the listener closes) and when the shared store does not answer.
type readiness struct {
	store    store.Store
	draining atomic.Bool
}

var errDraining = errors.New("shutting down")

func (r *readiness) Ping(ctx context.Context) error {
	if r.draining.Load() {
		return errDraining
	}
	if r.store == nil {
		return nil
	}
	return r.store.Ping(ctx)
}

// redisTLS returns the TLS settings for a rediss:// address, or nil.
func redisTLS(enabled bool) *tls.Config {
	if !enabled {
		return nil
	}
	return &tls.Config{MinVersion: tls.VersionTLS12}
}
