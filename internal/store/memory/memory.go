// Package memory is an in-process store.Store: a map with per-key TTLs,
// lazy expiry on read and a periodic janitor. It backs tests and single-node
// deployments that run without Redis/Valkey.
package memory

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/adiq/temotes/internal/store"
)

var _ store.Store = (*Store)(nil)

// ErrClosed is returned by operations on a closed store.
var ErrClosed = errors.New("memory store: closed")

// Options configures a Store. The zero value is valid.
type Options struct {
	// Now is the time source. Default time.Now.
	Now func() time.Time
	// JanitorInterval is how often expired keys are swept. Default 1m;
	// negative disables the janitor (expiry stays lazy).
	JanitorInterval time.Duration
}

type item struct {
	val      []byte
	expireAt int64 // unix nanos
}

// Store is an in-process store.Store.
type Store struct {
	now func() time.Time

	mu     sync.RWMutex
	items  map[string]item
	closed bool

	stop chan struct{}
	done chan struct{}
}

// New returns a Store with default options.
func New() *Store { return NewWithOptions(Options{}) }

// NewWithOptions returns a Store configured by o.
func NewWithOptions(o Options) *Store {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.JanitorInterval == 0 {
		o.JanitorInterval = time.Minute
	}
	s := &Store{
		now:   o.Now,
		items: make(map[string]item),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	if o.JanitorInterval > 0 {
		go s.janitor(o.JanitorInterval)
	} else {
		close(s.done)
	}
	return s
}

func (s *Store) janitor(every time.Duration) {
	defer close(s.done)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.sweep()
		}
	}
}

func (s *Store) sweep() {
	now := s.now().UnixNano()
	s.mu.Lock()
	for k, it := range s.items {
		if now >= it.expireAt {
			delete(s.items, k)
		}
	}
	s.mu.Unlock()
}

// Len reports the number of keys held, including expired keys not yet swept.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.items)
}

// Get implements store.Store.
func (s *Store) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	now := s.now().UnixNano()
	s.mu.RLock()
	it, ok := s.items[key]
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return nil, false, ErrClosed
	}
	if !ok || now >= it.expireAt {
		return nil, false, nil
	}
	out := make([]byte, len(it.val))
	copy(out, it.val)
	return out, true, nil
}

// Set implements store.Store.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return fmt.Errorf("memory store: set %q: ttl must be > 0, got %v", key, ttl)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	v := make([]byte, len(value))
	copy(v, value)
	exp := s.now().Add(ttl).UnixNano()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.items[key] = item{val: v, expireAt: exp}
	return nil
}

// Delete implements store.Store.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	delete(s.items, key)
	return nil
}

func noop() {}

// TryLock implements store.Store. The lock lives in the same keyspace as
// values, as it does in Redis.
func (s *Store) TryLock(ctx context.Context, key string, ttl time.Duration) (func(), bool, error) {
	if ttl <= 0 {
		return noop, false, fmt.Errorf("memory store: lock %q: ttl must be > 0, got %v", key, ttl)
	}
	if err := ctx.Err(); err != nil {
		return noop, false, err
	}
	var tok [16]byte
	_, _ = rand.Read(tok[:]) // crypto/rand.Read never fails on supported platforms
	token := tok[:]

	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return noop, false, ErrClosed
	}
	if it, ok := s.items[key]; ok && now.UnixNano() < it.expireAt {
		return noop, false, nil
	}
	s.items[key] = item{val: token, expireAt: now.Add(ttl).UnixNano()}

	var once sync.Once
	release := func() {
		once.Do(func() {
			now := s.now().UnixNano()
			s.mu.Lock()
			defer s.mu.Unlock()
			if it, ok := s.items[key]; ok && now < it.expireAt && string(it.val) == string(token) {
				delete(s.items, key)
			}
		})
	}
	return release, true, nil
}

// Ping implements store.Store.
func (s *Store) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ErrClosed
	}
	return nil
}

// Close stops the janitor and drops all keys. It is idempotent.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.items = map[string]item{}
	s.mu.Unlock()
	close(s.stop)
	<-s.done
	return nil
}
