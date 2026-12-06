// Package service aggregates emotes from the registered providers, provider
// by provider, through the two-tier cache. It is shared by every API
// version and knows nothing about HTTP routes or wire formats beyond the
// pluggable fragment encoders API packages register.
//
// The cached unit is one provider's emote set for one scope (global, or one
// channel), keyed "set:<provider>:global" or
// "set:<provider>:<platform>:<channel id>". A cached Set carries the
// normalised emotes plus, per registered encoder, the pre-encoded JSON array
// elements, a content hash and a code index, all built once per load. The
// one exception is the set of a directory provider (Kick) for a channel of
// its own platform: it lives in that channel's cached directory document
// (see channels.go), next to the channel itself.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/adiq/temotes/internal/cache"
	"github.com/adiq/temotes/internal/config"
	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/store"
)

// MaxProviders bounds how many providers one request may ask for (and how
// many a Registry used with the service may hold).
const MaxProviders = 8

// Status is the outcome for one provider in an aggregated response.
type Status uint8

const (
	// StatusOK: the provider's set was served (possibly while a background
	// refresh runs).
	StatusOK Status = iota
	// StatusDegraded: a stale set was served because the upstream is failing.
	StatusDegraded
	// StatusNotFound: the provider has no such channel (authoritative).
	StatusNotFound
	// StatusUnavailable: the upstream failed and nothing usable was cached.
	StatusUnavailable
)

var statusNames = [...]string{"ok", "degraded", "not_found", "unavailable"}

func (s Status) String() string {
	if int(s) < len(statusNames) {
		return statusNames[s]
	}
	return "unknown"
}

// Degraded reports whether the status means the answer may be incomplete.
func (s Status) Degraded() bool { return s == StatusDegraded || s == StatusUnavailable }

// ProviderResult is one provider's contribution to a Result.
type ProviderResult struct {
	Provider emote.Provider
	Status   Status
	// Set is nil for StatusNotFound and StatusUnavailable.
	Set *Set
	// Err is the upstream error for StatusDegraded / StatusUnavailable.
	Err  error
	Meta cache.Meta
}

// Hash is the set's content hash, or 0 without a set.
func (p *ProviderResult) Hash() uint64 {
	if p.Set == nil {
		return 0
	}
	return p.Set.hash
}

// Result holds per-provider outcomes in the requested order. It is a value
// type with fixed capacity so the hot path does not allocate it.
type Result struct {
	n     int
	items [MaxProviders]ProviderResult
}

// Len is the number of providers.
func (r *Result) Len() int { return r.n }

// At returns the i-th provider's outcome.
func (r *Result) At(i int) *ProviderResult { return &r.items[i] }

// Degraded reports whether any provider is degraded or unavailable.
func (r *Result) Degraded() bool {
	for i := 0; i < r.n; i++ {
		if r.items[i].Status.Degraded() {
			return true
		}
	}
	return false
}

// Scope selects global emotes or one channel's emotes.
type Scope struct {
	channel   emote.ChannelRef
	isChannel bool
}

// GlobalScope is the global emotes of each provider.
func GlobalScope() Scope { return Scope{} }

// ChannelScope is one channel's emotes. ch.ID must be the platform id.
func ChannelScope(ch emote.ChannelRef) Scope {
	if ch.Platform == "" {
		ch.Platform = emote.PlatformTwitch
	}
	return Scope{channel: ch, isChannel: true}
}

// IsChannel reports whether s is a channel scope.
func (s Scope) IsChannel() bool { return s.isChannel }

// Channel returns the channel of a channel scope.
func (s Scope) Channel() emote.ChannelRef { return s.channel }

// CacheMetrics receives cache events; *obs.Metrics implements it.
type CacheMetrics interface {
	ObserveCacheLookup(cache, result string)
	ObserveCacheRefresh(cache string, err error)
	ObserveCacheLoad(cache string, dur time.Duration, err error)
}

// Options configures a Service.
type Options struct {
	// Registry lists the providers, in canonical order. Required.
	Registry *provider.Registry
	// Resolve looks a Twitch user up by login or numeric id; it returns
	// provider.ErrNotFound (possibly wrapped) for unknown users. Required
	// for ResolveChannel. Other platforms are resolved through the
	// registry's directory providers (provider.Directory).
	Resolve func(ctx context.Context, loginOrID string) (User, error)
	// Encoders are the fragment encoders, typically one per API version.
	Encoders []Encoder
	// Cache holds TTLs and the memory budget (config.Cache).
	Cache config.Cache
	// Store is the shared tier; nil keeps everything in process.
	Store store.Store
	// Clock overrides the time source (tests).
	Clock cache.Clock
	// Metrics may be nil.
	Metrics CacheMetrics
	Logger  *slog.Logger
	// Cache tuning passed through to cache.Options (zero = cache defaults;
	// negative disables, as there). Mainly for deterministic tests.
	JitterFraction  float64
	FailureCooldown time.Duration
	LoadTimeout     time.Duration
}

// Service aggregates emote sets and resolves channels. It is safe for
// concurrent use.
type Service struct {
	reg      *provider.Registry
	resolve  func(context.Context, string) (User, error)
	encoders []Encoder
	byName   map[string]EncoderID
	logger   *slog.Logger
	clock    cache.Clock

	sets    *cache.Cache[*Set]
	byLogin *cache.Cache[User]
	byID    *cache.Cache[User]
	// docs holds directory documents (nil without directories).
	docs      *cache.Cache[*channelDoc]
	dirs      map[emote.Platform]provider.Directory
	platforms []emote.Platform

	globalPolicy  cache.Policy
	channelPolicy cache.Policy
	userPolicy    cache.Policy

	globalKeys map[emote.Provider]string

	warmMu   sync.Mutex
	warmStop context.CancelFunc
	warmDone chan struct{}
}

// Cache names used in logs and metrics.
const (
	CacheSets     = "emote_sets"
	CacheUsers    = "twitch_users"
	CacheChannels = "channel_documents"
)

// New builds a Service.
func New(o Options) (*Service, error) {
	if o.Registry == nil {
		return nil, errors.New("service: Registry is required")
	}
	if n := len(o.Registry.Names()); n == 0 || n > MaxProviders {
		return nil, fmt.Errorf("service: registry must hold 1..%d providers, has %d", MaxProviders, n)
	}
	if o.Cache.HardTTLFactor <= 0 {
		return nil, errors.New("service: Cache.HardTTLFactor must be >= 1")
	}
	logger := o.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &Service{
		reg:        o.Registry,
		resolve:    o.Resolve,
		encoders:   append([]Encoder(nil), o.Encoders...),
		byName:     make(map[string]EncoderID, len(o.Encoders)),
		logger:     logger,
		clock:      o.Clock,
		globalKeys: make(map[emote.Provider]string),
	}
	if s.clock == nil {
		s.clock = wallClock{}
	}
	for i, e := range s.encoders {
		if e.Name == "" || e.Encode == nil {
			return nil, fmt.Errorf("service: encoder %d has no name or Encode func", i)
		}
		if _, dup := s.byName[e.Name]; dup {
			return nil, fmt.Errorf("service: encoder %q registered twice", e.Name)
		}
		s.byName[e.Name] = EncoderID(i)
	}
	for _, p := range o.Registry.Names() {
		s.globalKeys[p] = "set:" + string(p) + ":global"
	}
	s.platforms = []emote.Platform{emote.PlatformTwitch}
	for _, d := range o.Registry.Directories() {
		pl := d.Platform()
		if pl == "" || pl == emote.PlatformTwitch || s.dirs[pl] != nil {
			return nil, fmt.Errorf("service: directory %q: platform %q is invalid or taken", d.Name(), pl)
		}
		if s.dirs == nil {
			s.dirs = map[emote.Platform]provider.Directory{}
		}
		s.dirs[pl] = d
		s.platforms = append(s.platforms, pl)
	}

	c := o.Cache
	s.globalPolicy = policy(c, c.TTLGlobalEmotes)
	s.channelPolicy = policy(c, c.TTLChannelEmotes)
	s.userPolicy = policy(c, c.TTLTwitchIdentifiers)

	mem := uint64(max(c.MemoryBytes, 16<<20))
	isNotFound := func(err error) bool { return errors.Is(err, provider.ErrNotFound) }

	// Memory budget: sets 7/8, users 1/16 each; directory documents, when
	// any are registered, take 1/16 from the sets.
	setsMem := mem * 7 / 8
	if len(s.dirs) > 0 {
		setsMem = mem * 13 / 16
	}

	var err error
	s.sets, err = cache.New(cache.Options[*Set]{
		Name:            CacheSets,
		JitterFraction:  o.JitterFraction,
		FailureCooldown: o.FailureCooldown,
		LoadTimeout:     o.LoadTimeout,
		Store:           o.Store,
		Codec:           setCodec{encoders: s.encoders},
		MemoryBytes:     setsMem,
		Weigh:           func(st *Set) uint32 { return st.weight },
		IsNotFound:      isNotFound,
		Clock:           o.Clock,
		Observer:        newObserver(o.Metrics, CacheSets),
		Logger:          logger,
	})
	if err != nil {
		return nil, err
	}
	newUsers := func(ns string) (*cache.Cache[User], error) {
		return cache.New(cache.Options[User]{
			Name:            CacheUsers,
			JitterFraction:  o.JitterFraction,
			FailureCooldown: o.FailureCooldown,
			LoadTimeout:     o.LoadTimeout,
			Store:           o.Store,
			Namespace:       ns,
			Codec:           userCodec{},
			MemoryBytes:     mem / 16,
			Weigh:           func(u User) uint32 { return uint32(64 + len(u.ID) + len(u.Login) + len(u.DisplayName) + len(u.Avatar)) },
			IsNotFound:      isNotFound,
			Clock:           o.Clock,
			Observer:        newObserver(o.Metrics, CacheUsers),
			Logger:          logger,
		})
	}
	if s.byLogin, err = newUsers("user:login:"); err != nil {
		_ = s.sets.Close()
		return nil, err
	}
	if s.byID, err = newUsers("user:id:"); err != nil {
		_ = s.sets.Close()
		_ = s.byLogin.Close()
		return nil, err
	}
	if len(s.dirs) > 0 {
		s.docs, err = cache.New(cache.Options[*channelDoc]{
			Name:            CacheChannels,
			JitterFraction:  o.JitterFraction,
			FailureCooldown: o.FailureCooldown,
			LoadTimeout:     o.LoadTimeout,
			Store:           o.Store,
			Namespace:       "channel:",
			Codec:           docCodec{sets: setCodec{encoders: s.encoders}},
			MemoryBytes:     mem / 16,
			Weigh:           weighDoc,
			IsNotFound:      isNotFound,
			Clock:           o.Clock,
			Observer:        newObserver(o.Metrics, CacheChannels),
			Logger:          logger,
		})
		if err != nil {
			_ = s.sets.Close()
			_ = s.byLogin.Close()
			_ = s.byID.Close()
			return nil, err
		}
	}
	return s, nil
}

func policy(c config.Cache, soft time.Duration) cache.Policy {
	return cache.Policy{
		Soft:         soft,
		Hard:         c.HardTTL(soft),
		StaleIfError: c.StaleIfError,
		Negative:     c.NegativeTTL,
	}
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

// Close stops the pre-warmer and the caches' background work. It does not
// close the Store.
func (s *Service) Close() error {
	s.StopWarmer()
	err := errors.Join(s.sets.Close(), s.byLogin.Close(), s.byID.Close())
	if s.docs != nil {
		err = errors.Join(err, s.docs.Close())
	}
	return err
}

// Registry returns the provider registry.
func (s *Service) Registry() *provider.Registry { return s.reg }

// EncoderID resolves a registered encoder by name.
func (s *Service) EncoderID(name string) (EncoderID, bool) {
	id, ok := s.byName[name]
	return id, ok
}

// Policy returns the freshness policy for a scope.
func (s *Service) Policy(scope Scope) cache.Policy {
	if scope.isChannel {
		return s.channelPolicy
	}
	return s.globalPolicy
}

// UserPolicy returns the freshness policy of channel resolution.
func (s *Service) UserPolicy() cache.Policy { return s.userPolicy }

// ErrTooManyProviders is returned by Emotes for more than MaxProviders.
var ErrTooManyProviders = errors.New("service: too many providers")

// UnknownProviderError is returned by Emotes for a provider that is not
// registered.
type UnknownProviderError struct{ Name emote.Provider }

func (e *UnknownProviderError) Error() string {
	return fmt.Sprintf("service: unknown provider %q", e.Name)
}

// Emotes fetches the requested providers' sets for scope, concurrently and
// independently, through the cache. A failing provider never fails the
// call: it is reported with its Status. The error is non-nil only for
// invalid input or a cancelled ctx.
func (s *Service) Emotes(ctx context.Context, scope Scope, providers []emote.Provider) (Result, error) {
	var res Result
	if len(providers) > MaxProviders {
		return res, ErrTooManyProviders
	}
	res.n = len(providers)
	keys, docs, err := s.keys(scope, providers)
	if err != nil {
		return res, err
	}
	pol := s.Policy(scope)

	// Fast path: every set is fresh in memory, no goroutines needed.
	pending := 0
	for i, p := range providers {
		it := &res.items[i]
		it.Provider = p
		var (
			v  *Set
			m  cache.Meta
			ok bool
		)
		if docs&(1<<i) != 0 {
			var d *channelDoc
			if d, m, ok = s.docs.GetFresh(keys[i], pol); ok {
				v = docSet(d, &m, scope)
			}
		} else {
			v, m, ok = s.sets.GetFresh(keys[i], pol)
		}
		if !ok {
			pending++
			continue
		}
		fill(it, v, m, nil)
	}
	if pending == 0 {
		return res, nil
	}

	type out struct {
		v   *Set
		m   cache.Meta
		err error
	}
	outs := make([]out, len(providers))
	g, gctx := errgroup.WithContext(ctx)
	for i, p := range providers {
		if res.items[i].Meta.Source != cache.SourceNone {
			continue
		}
		prov, _ := s.reg.Get(p)
		key := keys[i]
		if docs&(1<<i) != 0 {
			d, _, _ := s.nativeDirectory(scope, p)
			login, _ := d.NormalizeLogin(scope.channel.Login)
			g.Go(func() error {
				doc, m, err := s.docs.Get(gctx, key, pol, s.docLoader(d, login))
				outs[i] = out{docSet(doc, &m, scope), m, err}
				return nil
			})
			continue
		}
		g.Go(func() error {
			load := s.loader(prov, scope)
			v, m, err := s.sets.Get(gctx, key, pol, load)
			outs[i] = out{v, m, err}
			return nil // one provider's failure never cancels the others
		})
	}
	_ = g.Wait()
	if err := ctx.Err(); err != nil {
		return res, err
	}
	for i := range providers {
		if res.items[i].Meta.Source != cache.SourceNone {
			continue
		}
		fill(&res.items[i], outs[i].v, outs[i].m, outs[i].err)
	}
	return res, nil
}

func fill(it *ProviderResult, v *Set, m cache.Meta, err error) {
	it.Meta = m
	switch {
	case err != nil:
		it.Status, it.Err = StatusUnavailable, err
	case m.NotFound:
		it.Status = StatusNotFound
	case v == nil:
		it.Status, it.Err = StatusUnavailable, errors.New("service: empty cache value")
	case m.UpstreamErr != nil:
		it.Status, it.Set, it.Err = StatusDegraded, v, m.UpstreamErr
	default:
		it.Status, it.Set = StatusOK, v
	}
}

// keys builds the cache key of every provider. Channel keys share a single
// allocation. Bit i of docs is set when provider i's set is read from a
// directory document, keys[i] then being the document key.
func (s *Service) keys(scope Scope, providers []emote.Provider) (keys [MaxProviders]string, docs uint32, err error) {
	keys, err = s.setKeys(scope, providers)
	if err != nil || !scope.isChannel || len(s.dirs) == 0 {
		return keys, 0, err
	}
	for i, p := range providers {
		if _, key, ok := s.nativeDirectory(scope, p); ok {
			keys[i] = key
			docs |= 1 << i
		}
	}
	return keys, docs, nil
}

// setKeys builds the emote-set cache key of every provider.
func (s *Service) setKeys(scope Scope, providers []emote.Provider) ([MaxProviders]string, error) {
	var keys [MaxProviders]string
	size := 0
	for i, p := range providers {
		gk, ok := s.globalKeys[p]
		if !ok {
			return keys, &UnknownProviderError{Name: p}
		}
		if !scope.isChannel {
			keys[i] = gk
			continue
		}
		size += len("set:") + len(p) + 1 + len(scope.channel.Platform) + 1 + len(scope.channel.ID)
	}
	if !scope.isChannel {
		return keys, nil
	}
	buf := make([]byte, 0, size)
	for _, p := range providers {
		buf = append(buf, "set:"...)
		buf = append(buf, p...)
		buf = append(buf, ':')
		buf = append(buf, scope.channel.Platform...)
		buf = append(buf, ':')
		buf = append(buf, scope.channel.ID...)
	}
	all := string(buf)
	off := 0
	for i, p := range providers {
		n := len("set:") + len(p) + 1 + len(scope.channel.Platform) + 1 + len(scope.channel.ID)
		keys[i] = all[off : off+n]
		off += n
	}
	return keys, nil
}

func (s *Service) loader(p provider.Provider, scope Scope) cache.Loader[*Set] {
	return func(ctx context.Context) (*Set, error) {
		var (
			emotes []emote.Emote
			err    error
		)
		if scope.isChannel {
			emotes, err = p.Channel(ctx, scope.channel)
		} else {
			emotes, err = p.Global(ctx)
		}
		if err != nil {
			return nil, err
		}
		return buildSet(p.Name(), emotes, s.encoders), nil
	}
}
