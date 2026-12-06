// Package store is the shared, out-of-process tier of the cache: a plain
// byte-oriented key/value store with TTLs. Implementations: memory (tests,
// single-node without Redis) and redis (Redis or Valkey).
package store

import (
	"context"
	"time"
)

// Store must be safe for concurrent use. Values are opaque; callers handle
// encoding and compression.
type Store interface {
	// Get returns ok=false (and a nil error) when the key is absent.
	Get(ctx context.Context, key string) (value []byte, ok bool, err error)
	// Set stores value. ttl must be > 0; implementations reject ttl <= 0
	// with an error rather than storing a key that never expires.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	// TryLock acquires a best-effort distributed lock (SET NX PX). It
	// returns a release func when acquired; release is safe to call once
	// and only releases the lock if this caller still owns it.
	TryLock(ctx context.Context, key string, ttl time.Duration) (release func(), acquired bool, err error)
	// Ping reports whether the store is reachable (readiness checks).
	Ping(ctx context.Context) error
	Close() error
}
