// Package cache is a generic two-tier read-through cache with
// stale-while-revalidate, stale-if-error and negative caching.
//
// Tier 1 is a bounded, weight-evicted in-process map (otter). Tier 2 is a
// shared store.Store (Redis/Valkey) holding versioned, optionally
// zstd-compressed envelopes. Lookups go memory → store → loader; the store is
// strictly an optimisation and its failures never fail a request the loader
// can serve.
//
// Freshness rules for Get, by entry age under the caller's Policy (Soft,
// Hard and Negative are shortened by a deterministic per-entry jitter):
//
//   - age < Soft: served as is.
//   - Soft <= age < Hard: served with Meta.Stale, and one background refresh
//     is started (per key, at most one per RefreshRetryInterval, bounded by
//     MaxConcurrentRefreshes). With a Store, the refresh first re-reads the
//     store (another replica may have refreshed already) and then takes a
//     cross-replica lock; if the lock is held it is skipped.
//   - age >= Hard, or no entry: loaded synchronously, deduplicated per key.
//     Each caller waits under its own ctx; the shared load runs detached
//     from all of them, bounded by LoadTimeout.
//   - loader error: a previous value younger than Hard+StaleIfError is served
//     with Meta.Stale and Meta.UpstreamErr and a nil error; otherwise the
//     error is returned. Failures are not cached, but the key enters a
//     FailureCooldown during which the loader is not called.
//   - loader not-found (Options.IsNotFound): a negative entry is kept for
//     Policy.Negative; Get returns the zero T with Meta.NotFound.
//
// Shared-tier entries live for Hard+StaleIfError (Negative for negative
// entries) and carry their write time, so every replica computes the same age.
package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/maypok86/otter/v2"
	"golang.org/x/sync/singleflight"

	"github.com/adiq/temotes/internal/store"
)

// Codec turns a T into bytes for the shared tier and back.
type Codec[T any] interface {
	Encode(T) ([]byte, error)
	Decode([]byte) (T, error)
}

// Policy controls freshness for one Get call.
type Policy struct {
	Soft         time.Duration // fresh until Soft; after it, serve stale and refresh in the background
	Hard         time.Duration // after Hard the entry is unusable unless upstream is failing
	StaleIfError time.Duration // extra window past Hard during which a stale value may still be served when the loader fails
	Negative     time.Duration // how long a "not found" result is remembered; 0 disables negative caching
}

// Loader fetches the value from upstream. Returning an error for which
// Options.IsNotFound is true stores a negative entry.
type Loader[T any] func(ctx context.Context) (T, error)

// Meta describes how a Get was answered.
type Meta struct {
	Source      Source
	Age         time.Duration
	Stale       bool  // served past Soft
	NotFound    bool  // negative entry; value is the zero T
	UpstreamErr error // non-nil when a stale value was served because the loader failed
}

// Clock is the time source. Tests inject a fake one.
type Clock interface{ Now() time.Time }

// coarseClock is the default Clock: a process-wide otter.CoarseClock that
// reads the system time every coarseResolution in one goroutine. Reading it
// costs about as much as reading a variable, which matters because every
// Get reads the clock (twice: here and inside otter). Freshness windows are
// seconds to hours, so the lag is irrelevant.
type coarseClock struct{ c *otter.CoarseClock }

func (c coarseClock) Now() time.Time { return time.Unix(0, c.c.NowNano()) }

const coarseResolution = 5 * time.Millisecond

var sharedCoarseClock = sync.OnceValue(func() *otter.CoarseClock {
	return otter.NewCoarseClock(coarseResolution)
})

var (
	// ErrNotFound is the default not-found sentinel recognised when
	// Options.IsNotFound is nil.
	ErrNotFound = errors.New("cache: not found")
	// ErrInvalidPolicy is returned for a Policy with negative durations or
	// with both Soft and Hard zero.
	ErrInvalidPolicy = errors.New("cache: invalid policy")
	// ErrCooldown wraps the last loader error while a key is in its
	// post-failure cooldown and no stale value can be served.
	ErrCooldown = errors.New("cache: upstream cooling down after failure")
)

// Options configures a Cache. Zero values select the documented defaults.
type Options[T any] struct {
	// Name labels log lines.
	Name string
	// Store is the shared tier. nil means memory tier only.
	Store store.Store
	// Namespace is prepended to keys in the shared tier so several caches
	// can share one Store (e.g. "emotes:channel:"). Refresh locks use
	// "lock:"+Namespace+key.
	Namespace string
	// Codec serialises values for the shared tier. Required when Store is set.
	Codec Codec[T]

	// MemoryBytes is the hot-tier capacity in (approximate) bytes.
	// Default 64 MiB.
	MemoryBytes uint64
	// Weigh estimates the in-memory size of a value in bytes. Default: the
	// length of its Codec encoding (computed once per load), or 1 KiB when
	// there is no Codec. A fixed per-entry overhead plus len(key) is added.
	Weigh func(T) uint32

	// IsNotFound classifies loader errors as cacheable "not found".
	// Default errors.Is(err, ErrNotFound).
	IsNotFound func(error) bool

	// LoadTimeout bounds a synchronous (shared, deduplicated) load. It is
	// detached from the callers' contexts so one caller giving up does not
	// cancel the load for the others. Default 30s.
	LoadTimeout time.Duration
	// RefreshTimeout bounds a background refresh (and Refresh). It is also
	// the TTL of the cross-replica refresh lock. Default 15s.
	RefreshTimeout time.Duration
	// MaxConcurrentRefreshes bounds background refreshes in flight; when it
	// is reached further refreshes are skipped (a later stale read retries).
	// Default 64.
	MaxConcurrentRefreshes int
	// RefreshRetryInterval is the minimum gap between background refresh
	// attempts for one in-memory entry, e.g. after the refresh was skipped
	// because another replica held the lock. Each attempt first re-checks
	// the shared tier for a newer value. Default 1s.
	RefreshRetryInterval time.Duration
	// FailureCooldown is how long after a loader failure the loader is not
	// called again for that key; stale values (or the last error) are
	// served instead. Default 5s; negative disables.
	FailureCooldown time.Duration
	// StoreTimeout bounds each shared-tier operation on top of the request
	// context. Default 500ms.
	StoreTimeout time.Duration
	// JitterFraction shortens Soft, Hard and Negative by a deterministic
	// per-entry fraction in [0, JitterFraction) so entries written together
	// do not go stale together. Default 0.1; negative disables; must be < 1.
	JitterFraction float64
	// CompressAbove is the payload size in bytes above which shared-tier
	// payloads are zstd-compressed. Default 1024; negative disables.
	CompressAbove int

	// Clock is the time source for freshness and hot-tier expiry. Default: a
	// shared coarse clock (5ms resolution).
	Clock    Clock
	Observer Observer
	Logger   *slog.Logger
}

const (
	entryOverhead      = 96 // approximate bytes per hot-tier entry besides key and value
	defaultValueWeight = 1024
	cooldownCapacity   = 1 << 16
	storeErrLogEvery   = 10 * time.Second
)

type entry[T any] struct {
	val      T
	storedAt int64 // unix nanos
	soft     int64 // writer's policy, nanos (used by Peek)
	hard     int64
	expireAt int64   // hot-tier expiry, unix nanos
	jitter   float64 // fraction shaved off policy durations, in [0, JitterFraction)
	weight   uint32
	negative bool

	nextRefresh atomic.Int64 // unix nanos before which no background refresh is started
}

func (e *entry[T]) eff(d time.Duration) time.Duration {
	if e.jitter == 0 {
		return d
	}
	return d - time.Duration(float64(d)*e.jitter)
}

type failure struct {
	until int64
	err   error
}

// Cache is a two-tier read-through cache for values of type T. It is safe
// for concurrent use.
type Cache[T any] struct {
	name      string
	store     store.Store
	namespace string
	codec     Codec[T]
	weigh     func(T) uint32
	notFound  func(error) bool

	loadTimeout    time.Duration
	refreshTimeout time.Duration
	retryInterval  time.Duration
	cooldown       time.Duration
	storeTimeout   time.Duration
	jitter         float64
	compressAbove  int

	clock  Clock
	obs    Observer
	logger *slog.Logger

	mem       *otter.Cache[string, *entry[T]]
	failures  *otter.Cache[string, failure]
	sf        singleflight.Group
	inflight  sync.Map // key -> struct{}: background refreshes in flight
	sem       chan struct{}
	lastLogNs atomic.Int64

	mu     sync.RWMutex
	closed bool
	wg     sync.WaitGroup
}

// otterClock adapts a custom Clock for otter. Tick returns nil, so expiry is
// lazy (checked on access) rather than swept by a goroutine.
type otterClock struct{ c Clock }

func (o otterClock) NowNano() int64                      { return o.c.Now().UnixNano() }
func (o otterClock) Tick(time.Duration) <-chan time.Time { return nil }

// New builds a Cache.
func New[T any](opts Options[T]) (*Cache[T], error) {
	if opts.Store != nil && opts.Codec == nil {
		return nil, errors.New("cache: Codec is required when Store is set")
	}
	if opts.JitterFraction >= 1 {
		return nil, fmt.Errorf("cache: JitterFraction must be < 1, got %v", opts.JitterFraction)
	}
	c := &Cache[T]{
		name:           opts.Name,
		store:          opts.Store,
		namespace:      opts.Namespace,
		codec:          opts.Codec,
		weigh:          opts.Weigh,
		notFound:       opts.IsNotFound,
		loadTimeout:    durOr(opts.LoadTimeout, 30*time.Second),
		refreshTimeout: durOr(opts.RefreshTimeout, 15*time.Second),
		retryInterval:  durOr(opts.RefreshRetryInterval, time.Second),
		cooldown:       durOr(opts.FailureCooldown, 5*time.Second),
		storeTimeout:   durOr(opts.StoreTimeout, 500*time.Millisecond),
		jitter:         opts.JitterFraction,
		compressAbove:  opts.CompressAbove,
		clock:          opts.Clock,
		obs:            opts.Observer,
		logger:         opts.Logger,
	}
	if c.notFound == nil {
		c.notFound = func(err error) bool { return errors.Is(err, ErrNotFound) }
	}
	switch {
	case c.jitter == 0:
		c.jitter = 0.1
	case c.jitter < 0:
		c.jitter = 0
	}
	if c.compressAbove == 0 {
		c.compressAbove = 1024
	}
	if c.obs == nil {
		c.obs = NopObserver{}
	}
	if c.logger == nil {
		c.logger = slog.Default()
	}
	if c.name != "" {
		c.logger = c.logger.With("cache", c.name)
	}
	maxRefresh := opts.MaxConcurrentRefreshes
	if maxRefresh <= 0 {
		maxRefresh = 64
	}
	c.sem = make(chan struct{}, maxRefresh)
	memBytes := opts.MemoryBytes
	if memBytes == 0 {
		memBytes = 64 << 20
	}

	var oc otter.Clock
	if c.clock == nil {
		cc := sharedCoarseClock()
		c.clock, oc = coarseClock{cc}, cc
	} else {
		oc = otterClock{c.clock}
	}
	clk := c.clock
	ttlLeft := func(expireAt int64) time.Duration {
		d := time.Duration(expireAt - clk.Now().UnixNano())
		if d <= 0 {
			return time.Nanosecond
		}
		return d
	}
	mem, err := otter.New(&otter.Options[string, *entry[T]]{
		MaximumWeight: memBytes,
		Weigher:       func(_ string, e *entry[T]) uint32 { return e.weight },
		ExpiryCalculator: otter.ExpiryWritingFunc(func(e otter.Entry[string, *entry[T]]) time.Duration {
			return ttlLeft(e.Value.expireAt)
		}),
		Clock:  oc,
		Logger: otterLogger{c.logger},
	})
	if err != nil {
		return nil, fmt.Errorf("cache: hot tier: %w", err)
	}
	c.mem = mem
	failures, err := otter.New(&otter.Options[string, failure]{
		MaximumSize: cooldownCapacity,
		ExpiryCalculator: otter.ExpiryWritingFunc(func(e otter.Entry[string, failure]) time.Duration {
			return ttlLeft(e.Value.until)
		}),
		Clock:  oc,
		Logger: otterLogger{c.logger},
	})
	if err != nil {
		mem.StopAllGoroutines()
		return nil, fmt.Errorf("cache: cooldown table: %w", err)
	}
	c.failures = failures
	return c, nil
}

func durOr(d, def time.Duration) time.Duration {
	switch {
	case d == 0:
		return def
	case d < 0:
		return 0
	default:
		return d
	}
}

type otterLogger struct{ l *slog.Logger }

func (o otterLogger) Warn(ctx context.Context, msg string, err error) {
	o.l.WarnContext(ctx, msg, "err", err)
}

func (o otterLogger) Error(ctx context.Context, msg string, err error) {
	o.l.ErrorContext(ctx, msg, "err", err)
}

func (p Policy) normalize() (Policy, error) {
	if p.Soft < 0 || p.Hard < 0 || p.StaleIfError < 0 || p.Negative < 0 {
		return p, ErrInvalidPolicy
	}
	if p.Hard < p.Soft {
		p.Hard = p.Soft
	}
	if p.Hard == 0 {
		return p, ErrInvalidPolicy
	}
	return p, nil
}

// retention is how long a positive entry is kept in either tier.
func (p Policy) retention() time.Duration { return p.Hard + p.StaleIfError }

type found[T any] struct {
	e   *entry[T]
	src Source
}

// Get returns the value for key, loading it with load when neither tier has
// a usable entry. See the package documentation for the freshness rules.
func (c *Cache[T]) Get(ctx context.Context, key string, p Policy, load Loader[T]) (T, Meta, error) {
	var zero T
	p, err := p.normalize()
	if err != nil {
		return zero, Meta{}, err
	}
	if load == nil {
		return zero, Meta{}, errors.New("cache: nil loader")
	}
	now := c.clock.Now().UnixNano()

	var prev found[T]
	if e, ok := c.mem.GetIfPresent(key); ok {
		if v, m, done := c.serve(ctx, key, p, load, e, now, SourceMemory); done {
			return v, m, nil
		}
		if !e.negative {
			prev = found[T]{e, SourceMemory}
		}
	}
	if c.store != nil {
		if e := c.storeGet(ctx, key); e != nil && (prev.e == nil || e.storedAt > prev.e.storedAt) {
			c.promote(key, e, p)
			if v, m, done := c.serve(ctx, key, p, load, e, now, SourceStore); done {
				return v, m, nil
			}
			if !e.negative {
				prev = found[T]{e, SourceStore}
			}
		}
	}
	c.obs.Miss()
	return c.loadSync(ctx, key, p, load, prev)
}

// GetFresh answers from the in-process tier only, and only when it holds an
// entry that is fresh under p (a positive entry younger than Soft, or a live
// negative entry). It never loads, never reads the shared tier and never
// starts a refresh; on ok=false the caller falls back to Get. It lets a
// caller that fans out over several keys skip the fan-out (goroutines) when
// every key is hot. A served entry is reported to the Observer as a hit.
func (c *Cache[T]) GetFresh(key string, p Policy) (T, Meta, bool) {
	var zero T
	e, ok := c.mem.GetIfPresent(key)
	if !ok {
		return zero, Meta{}, false
	}
	age := max(0, time.Duration(c.clock.Now().UnixNano()-e.storedAt))
	if e.negative {
		if age < e.eff(p.Negative) {
			c.obs.NegativeHit(SourceMemory)
			return zero, Meta{Source: SourceMemory, Age: age, NotFound: true}, true
		}
		return zero, Meta{}, false
	}
	if age < e.eff(p.Soft) {
		c.obs.Hit(SourceMemory)
		return e.val, Meta{Source: SourceMemory, Age: age}, true
	}
	return zero, Meta{}, false
}

// serve answers from e when it is usable under p. done=false means the
// caller must keep looking (entry past Hard, or an expired negative).
func (c *Cache[T]) serve(ctx context.Context, key string, p Policy, load Loader[T], e *entry[T], now int64, src Source) (T, Meta, bool) {
	var zero T
	age := time.Duration(now - e.storedAt)
	if age < 0 {
		age = 0
	}
	if e.negative {
		if age < e.eff(p.Negative) {
			c.obs.NegativeHit(src)
			return zero, Meta{Source: src, Age: age, NotFound: true}, true
		}
		return zero, Meta{}, false
	}
	if age < e.eff(p.Soft) {
		c.obs.Hit(src)
		return e.val, Meta{Source: src, Age: age}, true
	}
	if age < e.eff(p.Hard) {
		c.obs.Hit(src)
		c.obs.StaleServed(false)
		c.maybeRefresh(ctx, key, p, load, e, now)
		return e.val, Meta{Source: src, Age: age, Stale: true}, true
	}
	return zero, Meta{}, false
}

type loadResult[T any] struct {
	e   *entry[T] // nil on error; negative entry on not-found
	src Source
	err error
}

func (c *Cache[T]) loadSync(ctx context.Context, key string, p Policy, load Loader[T], prev found[T]) (T, Meta, error) {
	var zero T
	if f, ok := c.coolingDown(key); ok {
		return c.fallback(prev, p, fmt.Errorf("%w: %w", ErrCooldown, f.err))
	}
	ch := c.sf.DoChan(key, func() (any, error) {
		return c.doLoad(ctx, key, p, load, false, c.loadTimeout), nil
	})
	select {
	case <-ctx.Done():
		return zero, Meta{}, ctx.Err()
	case r := <-ch:
		res, _ := r.Val.(*loadResult[T])
		if res == nil {
			return zero, Meta{}, errors.New("cache: internal: missing load result")
		}
		if res.err != nil {
			return c.fallback(prev, p, res.err)
		}
		age := time.Duration(0)
		if res.src != SourceUpstream {
			age = max(0, time.Duration(c.clock.Now().UnixNano()-res.e.storedAt))
		}
		if res.e.negative {
			return zero, Meta{Source: res.src, Age: age, NotFound: true}, nil
		}
		return res.e.val, Meta{Source: res.src, Age: age}, nil
	}
}

// fallback serves prev under stale-if-error, or returns err.
func (c *Cache[T]) fallback(prev found[T], p Policy, err error) (T, Meta, error) {
	var zero T
	if prev.e != nil {
		age := max(0, time.Duration(c.clock.Now().UnixNano()-prev.e.storedAt))
		if age < p.retention() {
			c.obs.StaleServed(true)
			return prev.e.val, Meta{Source: prev.src, Age: age, Stale: true, UpstreamErr: err}, nil
		}
	}
	return zero, Meta{}, err
}

// doLoad runs inside the per-key singleflight. Unless force is set it first
// re-checks the hot tier, so a caller that missed just before another load
// finished does not load again.
func (c *Cache[T]) doLoad(parent context.Context, key string, p Policy, load Loader[T], force bool, timeout time.Duration) *loadResult[T] {
	if !force {
		if e, ok := c.mem.GetIfPresent(key); ok {
			age := time.Duration(c.clock.Now().UnixNano() - e.storedAt)
			if (e.negative && age < e.eff(p.Negative)) || (!e.negative && age < e.eff(p.Soft)) {
				return &loadResult[T]{e: e, src: SourceMemory}
			}
		}
	}
	ctx := context.WithoutCancel(parent)
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	start := time.Now()
	v, err := callLoader(ctx, load)
	d := time.Since(start)
	now := c.clock.Now().UnixNano()

	switch {
	case err == nil:
		c.obs.Load(d, LoadOK)
		c.failures.Invalidate(key)
		var payload []byte
		if c.codec != nil && (c.store != nil || c.weigh == nil) {
			b, encErr := c.codec.Encode(v)
			if encErr != nil {
				c.storeErr(ctx, "encode", encErr)
			} else {
				payload = b
			}
		}
		e := c.newEntry(key, v, false, payload, now, p)
		c.setMem(key, e, now+int64(p.retention()))
		if payload != nil {
			c.storeSet(ctx, key, e, payload, p.retention())
		}
		return &loadResult[T]{e: e, src: SourceUpstream}
	case c.notFound(err):
		c.obs.Load(d, LoadNotFound)
		c.failures.Invalidate(key)
		var zero T
		e := c.newEntry(key, zero, true, nil, now, p)
		if p.Negative > 0 {
			c.setMem(key, e, now+int64(p.Negative))
			c.storeSet(ctx, key, e, nil, p.Negative)
		} else {
			// Not remembering the miss, but the old value is gone upstream:
			// drop it from both tiers so it is not served stale.
			c.mem.Invalidate(key)
			c.storeDelete(ctx, key)
		}
		return &loadResult[T]{e: e, src: SourceUpstream}
	default:
		c.obs.Load(d, LoadError)
		if c.cooldown > 0 {
			c.failures.Set(key, failure{until: now + int64(c.cooldown), err: err})
		}
		return &loadResult[T]{err: err}
	}
}

func callLoader[T any](ctx context.Context, load Loader[T]) (v T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			v, err = zero, fmt.Errorf("cache: loader panicked: %v", r)
		}
	}()
	return load(ctx)
}

func (c *Cache[T]) coolingDown(key string) (failure, bool) {
	f, ok := c.failures.GetIfPresent(key)
	if !ok || c.clock.Now().UnixNano() >= f.until {
		return failure{}, false
	}
	return f, true
}

func (c *Cache[T]) newEntry(key string, v T, negative bool, payload []byte, storedAt int64, p Policy) *entry[T] {
	e := &entry[T]{
		val:      v,
		storedAt: storedAt,
		soft:     int64(p.Soft),
		hard:     int64(p.Hard),
		negative: negative,
		jitter:   c.jitterFor(key, storedAt),
	}
	if negative {
		e.soft, e.hard = int64(p.Negative), int64(p.Negative)
	}
	e.weight = c.weightOf(key, v, negative, payload)
	return e
}

func (c *Cache[T]) weightOf(key string, v T, negative bool, payload []byte) uint32 {
	var w uint64 = entryOverhead + uint64(len(key))
	switch {
	case negative:
	case c.weigh != nil:
		w += uint64(c.weigh(v))
	case payload != nil:
		w += uint64(len(payload))
	default:
		w += defaultValueWeight
	}
	return uint32(min(w, math.MaxUint32))
}

// jitterFor derives a deterministic fraction from key and storedAt, so every
// replica computes the same effective freshness for the same stored entry.
func (c *Cache[T]) jitterFor(key string, storedAt int64) float64 {
	if c.jitter == 0 {
		return 0
	}
	h := uint64(14695981039346656037)
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= 1099511628211
	}
	// splitmix64 finaliser over key hash and timestamp.
	x := h ^ uint64(storedAt)
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return c.jitter * float64(x>>11) / float64(1<<53)
}

func (c *Cache[T]) setMem(key string, e *entry[T], expireAt int64) {
	if expireAt <= c.clock.Now().UnixNano() {
		return
	}
	e.expireAt = expireAt
	c.mem.Set(key, e)
}

// promote copies a store hit into the hot tier for as long as the caller's
// policy would retain it.
func (c *Cache[T]) promote(key string, e *entry[T], p Policy) {
	keep := p.retention()
	if e.negative {
		keep = p.Negative
	}
	if keep <= 0 {
		return
	}
	if cur, ok := c.mem.GetIfPresent(key); ok && cur.storedAt >= e.storedAt {
		return
	}
	c.setMem(key, e, e.storedAt+int64(keep))
}

func (c *Cache[T]) storeKey(key string) string { return c.namespace + key }

func (c *Cache[T]) storeGet(ctx context.Context, key string) *entry[T] {
	sctx, cancel := c.storeCtx(ctx)
	defer cancel()
	b, ok, err := c.store.Get(sctx, c.storeKey(key))
	if err != nil {
		if ctx.Err() == nil {
			c.storeErr(ctx, "get", err)
		}
		return nil
	}
	if !ok {
		return nil
	}
	env, err := decodeEnvelope(b)
	if err != nil {
		c.storeErr(ctx, "decode", err)
		return nil
	}
	var v T
	if !env.negative {
		v, err = c.codec.Decode(env.payload)
		if err != nil {
			c.storeErr(ctx, "decode", err)
			return nil
		}
	}
	e := &entry[T]{
		val:      v,
		storedAt: env.storedAt,
		soft:     env.soft,
		hard:     env.hard,
		negative: env.negative,
		jitter:   c.jitterFor(key, env.storedAt),
	}
	e.weight = c.weightOf(key, v, env.negative, env.payload)
	return e
}

func (c *Cache[T]) storeSet(ctx context.Context, key string, e *entry[T], payload []byte, ttl time.Duration) {
	if c.store == nil || ttl <= 0 {
		return
	}
	b := encodeEnvelope(envelope{
		storedAt: e.storedAt,
		soft:     e.soft,
		hard:     e.hard,
		negative: e.negative,
		payload:  payload,
	}, c.compressAbove)
	sctx, cancel := c.storeCtx(context.WithoutCancel(ctx))
	defer cancel()
	if err := c.store.Set(sctx, c.storeKey(key), b, ttl); err != nil {
		c.storeErr(ctx, "set", err)
	}
}

func (c *Cache[T]) storeDelete(ctx context.Context, key string) {
	if c.store == nil {
		return
	}
	sctx, cancel := c.storeCtx(context.WithoutCancel(ctx))
	defer cancel()
	if err := c.store.Delete(sctx, c.storeKey(key)); err != nil {
		c.storeErr(ctx, "delete", err)
	}
}

func (c *Cache[T]) storeCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.storeTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.storeTimeout)
}

// storeErr reports a shared-tier failure: always to the Observer, and to
// the log at most once per storeErrLogEvery so an outage does not flood it.
func (c *Cache[T]) storeErr(ctx context.Context, op string, err error) {
	c.obs.StoreError(op, err)
	now := time.Now().UnixNano()
	last := c.lastLogNs.Load()
	if now-last < int64(storeErrLogEvery) || !c.lastLogNs.CompareAndSwap(last, now) {
		return
	}
	c.logger.WarnContext(ctx, "cache: shared tier error (continuing without it)", "op", op, "err", err)
}

// maybeRefresh starts at most one background refresh per entry per
// RefreshRetryInterval, deduplicated per key and bounded in concurrency.
func (c *Cache[T]) maybeRefresh(ctx context.Context, key string, p Policy, load Loader[T], e *entry[T], now int64) {
	next := e.nextRefresh.Load()
	if now < next || !e.nextRefresh.CompareAndSwap(next, now+int64(c.retryInterval)) {
		return
	}
	if _, ok := c.coolingDown(key); ok {
		c.obs.RefreshSkipped(SkipCooldown)
		return
	}
	if _, loaded := c.inflight.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	select {
	case c.sem <- struct{}{}:
	default:
		c.inflight.Delete(key)
		c.obs.RefreshSkipped(SkipBusy)
		return
	}
	c.mu.RLock()
	if c.closed {
		c.mu.RUnlock()
		<-c.sem
		c.inflight.Delete(key)
		return
	}
	c.wg.Add(1)
	c.mu.RUnlock()
	go func() {
		defer c.wg.Done()
		defer func() { <-c.sem }()
		defer c.inflight.Delete(key)
		c.backgroundRefresh(ctx, key, p, load, e)
	}()
}

func (c *Cache[T]) backgroundRefresh(parent context.Context, key string, p Policy, load Loader[T], cur *entry[T]) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), c.refreshTimeout)
	defer cancel()
	if c.store != nil {
		// Another replica may already have refreshed this key.
		if se := c.storeGet(ctx, key); se != nil && se.storedAt > cur.storedAt {
			now := c.clock.Now().UnixNano()
			c.promote(key, se, p)
			age := time.Duration(now - se.storedAt)
			if (se.negative && age < se.eff(p.Negative)) || (!se.negative && age < se.eff(p.Soft)) {
				c.obs.RefreshSkipped(SkipStoreFresher)
				return
			}
		}
		release, ok, err := c.store.TryLock(ctx, "lock:"+c.storeKey(key), c.refreshTimeout)
		switch {
		case err != nil:
			// Store trouble must not stop refreshes: proceed unlocked.
			c.storeErr(ctx, "lock", err)
		case !ok:
			c.obs.RefreshSkipped(SkipLocked)
			return
		}
		if release != nil {
			defer release()
		}
	}
	r, _, _ := c.sf.Do(key, func() (any, error) {
		return c.doLoad(ctx, key, p, load, false, c.refreshTimeout), nil
	})
	res, _ := r.(*loadResult[T])
	c.obs.RefreshDone(res != nil && res.err == nil)
}

// Refresh forces a load of key now and stores the result in both tiers. It
// is meant for pre-warmers. A not-found result stores a negative entry and
// returns nil. It joins a load of the same key already in flight.
func (c *Cache[T]) Refresh(ctx context.Context, key string, p Policy, load Loader[T]) error {
	p, err := p.normalize()
	if err != nil {
		return err
	}
	if load == nil {
		return errors.New("cache: nil loader")
	}
	ch := c.sf.DoChan(key, func() (any, error) {
		return c.doLoad(ctx, key, p, load, true, c.refreshTimeout), nil
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case r := <-ch:
		res, _ := r.Val.(*loadResult[T])
		if res == nil {
			return errors.New("cache: internal: missing load result")
		}
		return res.err
	}
}

// Peek returns the cached value without loading. Freshness is judged by the
// policy the entry was written with: ok is true for a positive entry younger
// than its Hard (Meta.Stale past Soft) and for a live negative entry
// (Meta.NotFound). A store hit is promoted to memory.
func (c *Cache[T]) Peek(ctx context.Context, key string) (T, Meta, bool) {
	var zero T
	now := c.clock.Now().UnixNano()
	if e, ok := c.mem.GetIfPresent(key); ok {
		if v, m, ok := peekEntry(e, now, SourceMemory); ok {
			return v, m, true
		}
	}
	if c.store == nil {
		return zero, Meta{}, false
	}
	e := c.storeGet(ctx, key)
	if e == nil {
		return zero, Meta{}, false
	}
	v, m, ok := peekEntry(e, now, SourceStore)
	if ok {
		if cur, found := c.mem.GetIfPresent(key); !found || cur.storedAt < e.storedAt {
			c.setMem(key, e, e.storedAt+e.hard)
		}
	}
	return v, m, ok
}

func peekEntry[T any](e *entry[T], now int64, src Source) (T, Meta, bool) {
	var zero T
	age := max(0, time.Duration(now-e.storedAt))
	if age >= e.eff(time.Duration(e.hard)) {
		return zero, Meta{}, false
	}
	if e.negative {
		return zero, Meta{Source: src, Age: age, NotFound: true}, true
	}
	return e.val, Meta{Source: src, Age: age, Stale: age >= e.eff(time.Duration(e.soft))}, true
}

// Invalidate drops key from both tiers (in this replica's hot tier only;
// other replicas keep their in-memory copy until it goes stale) and clears
// its failure cooldown. It returns the shared tier's error, if any.
func (c *Cache[T]) Invalidate(ctx context.Context, key string) error {
	c.mem.Invalidate(key)
	c.failures.Invalidate(key)
	if c.store == nil {
		return nil
	}
	sctx, cancel := c.storeCtx(ctx)
	defer cancel()
	if err := c.store.Delete(sctx, c.storeKey(key)); err != nil {
		c.obs.StoreError("delete", err)
		return fmt.Errorf("cache: invalidate %q: %w", key, err)
	}
	return nil
}

// Close stops background refreshes from starting, waits for running ones
// (each bounded by RefreshTimeout) and releases the hot tier's goroutines.
// It does not close the Store. Get keeps working after Close, without
// background refreshes.
func (c *Cache[T]) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	c.wg.Wait()
	c.mem.StopAllGoroutines()
	c.failures.StopAllGoroutines()
	return nil
}
