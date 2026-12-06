// Package redis is a store.Store backed by Redis or Valkey via rueidis.
//
// Only commands common to Redis >= 6 and Valkey are used (GET, SET PX/NX,
// DEL, EVALSHA/EVAL, PING). rueidis server-assisted client-side caching is
// deliberately disabled: the cache package already keeps a bounded hot tier
// in process, so a second in-process copy would only duplicate memory, and
// CLIENT TRACKING is not supported by miniredis, which the tests run against.
package redis

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/redis/rueidis"

	"github.com/adiq/temotes/internal/store"
)

var _ store.Store = (*Store)(nil)

// DefaultKeyPrefix namespaces every key so v2 can share an instance with the
// previous deployment's keys.
const DefaultKeyPrefix = "temotes:v2:"

// Config configures a Store.
type Config struct {
	// Addr is host:port. Required.
	Addr     string
	Username string
	Password string
	DB       int
	// KeyPrefix is prepended to every key (values and locks). Empty means
	// DefaultKeyPrefix.
	KeyPrefix string
	// DialTimeout bounds establishing a connection. Default 2s.
	DialTimeout time.Duration
	// CommandTimeout bounds every command, on top of the caller's ctx.
	// Default 500ms; negative disables the extra bound.
	CommandTimeout time.Duration
	// TLS enables TLS when non-nil.
	TLS *tls.Config
	// ClientName is sent with CLIENT SETNAME/HELLO. Default "temotes".
	ClientName string
}

// Store is a Redis/Valkey-backed store.Store.
type Store struct {
	client  rueidis.Client
	prefix  string
	timeout time.Duration

	closeOnce sync.Once
}

// releaseScript deletes the lock only if it still holds our token.
var releaseScript = rueidis.NewLuaScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`)

// New connects to Redis/Valkey. rueidis dials eagerly, so New returns an
// error when the server is unreachable at startup; afterwards the client
// reconnects on its own and individual commands fail until it does.
func New(cfg Config) (*Store, error) {
	if cfg.Addr == "" {
		return nil, errors.New("redis store: Addr is required")
	}
	if cfg.KeyPrefix == "" {
		cfg.KeyPrefix = DefaultKeyPrefix
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 2 * time.Second
	}
	if cfg.CommandTimeout == 0 {
		cfg.CommandTimeout = 500 * time.Millisecond
	}
	if cfg.ClientName == "" {
		cfg.ClientName = "temotes"
	}
	client, err := rueidis.NewClient(rueidis.ClientOption{
		InitAddress:       []string{cfg.Addr},
		Username:          cfg.Username,
		Password:          cfg.Password,
		SelectDB:          cfg.DB,
		ClientName:        cfg.ClientName,
		TLSConfig:         cfg.TLS,
		Dialer:            net.Dialer{Timeout: cfg.DialTimeout},
		ForceSingleClient: true,
		DisableCache:      true,
	})
	if err != nil {
		return nil, fmt.Errorf("redis store: connect %s: %w", cfg.Addr, err)
	}
	return &Store{client: client, prefix: cfg.KeyPrefix, timeout: cfg.CommandTimeout}, nil
}

func (s *Store) ctx(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, s.timeout)
}

func (s *Store) key(k string) string { return s.prefix + k }

// pxMillis converts ttl to whole milliseconds, rounding up so a sub-ms ttl
// never becomes PX 0 (which Redis rejects).
func pxMillis(ttl time.Duration) int64 {
	ms := int64(ttl / time.Millisecond)
	if ttl%time.Millisecond != 0 {
		ms++
	}
	return ms
}

// Get implements store.Store.
func (s *Store) Get(ctx context.Context, key string) ([]byte, bool, error) {
	ctx, cancel := s.ctx(ctx)
	defer cancel()
	v, err := s.client.Do(ctx, s.client.B().Get().Key(s.key(key)).Build()).AsBytes()
	if err != nil {
		if rueidis.IsRedisNil(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("redis store: get: %w", err)
	}
	if v == nil {
		v = []byte{}
	}
	return v, true, nil
}

// Set implements store.Store. It rejects ttl <= 0.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return fmt.Errorf("redis store: set %q: ttl must be > 0, got %v", key, ttl)
	}
	ctx, cancel := s.ctx(ctx)
	defer cancel()
	cmd := s.client.B().Set().Key(s.key(key)).Value(rueidis.BinaryString(value)).PxMilliseconds(pxMillis(ttl)).Build()
	if err := s.client.Do(ctx, cmd).Error(); err != nil {
		return fmt.Errorf("redis store: set: %w", err)
	}
	return nil
}

// Delete implements store.Store.
func (s *Store) Delete(ctx context.Context, key string) error {
	ctx, cancel := s.ctx(ctx)
	defer cancel()
	if err := s.client.Do(ctx, s.client.B().Del().Key(s.key(key)).Build()).Error(); err != nil {
		return fmt.Errorf("redis store: del: %w", err)
	}
	return nil
}

func noop() {}

// TryLock implements store.Store with SET NX PX and a random token; release
// is a compare-and-delete Lua script so it never frees another owner's lock.
func (s *Store) TryLock(ctx context.Context, key string, ttl time.Duration) (func(), bool, error) {
	if ttl <= 0 {
		return noop, false, fmt.Errorf("redis store: lock %q: ttl must be > 0, got %v", key, ttl)
	}
	var raw [16]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never fails on supported platforms
	token := hex.EncodeToString(raw[:])
	k := s.key(key)

	cctx, cancel := s.ctx(ctx)
	defer cancel()
	cmd := s.client.B().Set().Key(k).Value(token).Nx().PxMilliseconds(pxMillis(ttl)).Build()
	if err := s.client.Do(cctx, cmd).Error(); err != nil {
		if rueidis.IsRedisNil(err) {
			return noop, false, nil // NX not satisfied: someone else holds it
		}
		return noop, false, fmt.Errorf("redis store: lock: %w", err)
	}

	// Release is detached from the caller's ctx (which may be done by the
	// time the work finishes) but still bounded.
	detached := context.WithoutCancel(ctx)
	var once sync.Once
	release := func() {
		once.Do(func() {
			timeout := s.timeout
			if timeout <= 0 {
				timeout = 2 * time.Second
			}
			rctx, cancel := context.WithTimeout(detached, timeout)
			defer cancel()
			// Best effort: on failure the lock simply expires after ttl.
			_ = releaseScript.Exec(rctx, s.client, []string{k}, []string{token}).Error()
		})
	}
	return release, true, nil
}

// Ping implements store.Store.
func (s *Store) Ping(ctx context.Context) error {
	ctx, cancel := s.ctx(ctx)
	defer cancel()
	if err := s.client.Do(ctx, s.client.B().Ping().Build()).Error(); err != nil {
		return fmt.Errorf("redis store: ping: %w", err)
	}
	return nil
}

// Close closes the client. It is idempotent.
func (s *Store) Close() error {
	s.closeOnce.Do(s.client.Close)
	return nil
}
