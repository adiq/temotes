// Package storetest is a conformance suite every store.Store implementation
// runs from its own tests.
package storetest

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/store"
)

// Harness describes one store under test.
type Harness struct {
	// New returns a fresh, empty store. It is closed by the suite.
	New func(t *testing.T) store.Store
	// Advance moves the store's notion of time forward by d (fake clock,
	// miniredis FastForward, ...).
	Advance func(d time.Duration)
}

// Run executes the conformance suite.
func Run(t *testing.T, h Harness) {
	t.Helper()
	ctx := context.Background()

	newStore := func(t *testing.T) store.Store {
		s := h.New(t)
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	t.Run("GetMissing", func(t *testing.T) {
		s := newStore(t)
		v, ok, err := s.Get(ctx, "missing")
		if err != nil || ok || v != nil {
			t.Fatalf("Get(missing) = %q, %v, %v; want nil, false, nil", v, ok, err)
		}
	})

	t.Run("SetGetDelete", func(t *testing.T) {
		s := newStore(t)
		val := []byte("hello\x00world")
		if err := s.Set(ctx, "k", val, time.Minute); err != nil {
			t.Fatalf("Set: %v", err)
		}
		val[0] = 'X' // the store must not alias the caller's slice
		got, ok, err := s.Get(ctx, "k")
		if err != nil || !ok || !bytes.Equal(got, []byte("hello\x00world")) {
			t.Fatalf("Get = %q, %v, %v", got, ok, err)
		}
		if err := s.Delete(ctx, "k"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, ok, _ := s.Get(ctx, "k"); ok {
			t.Fatal("key present after Delete")
		}
		if err := s.Delete(ctx, "k"); err != nil {
			t.Fatalf("Delete of absent key: %v", err)
		}
	})

	t.Run("EmptyValue", func(t *testing.T) {
		s := newStore(t)
		if err := s.Set(ctx, "e", []byte{}, time.Minute); err != nil {
			t.Fatalf("Set: %v", err)
		}
		got, ok, err := s.Get(ctx, "e")
		if err != nil || !ok || len(got) != 0 {
			t.Fatalf("Get = %q, %v, %v", got, ok, err)
		}
	})

	t.Run("RejectsNonPositiveTTL", func(t *testing.T) {
		s := newStore(t)
		for _, ttl := range []time.Duration{0, -time.Second} {
			if err := s.Set(ctx, "k", []byte("v"), ttl); err == nil {
				t.Fatalf("Set(ttl=%v) = nil; want error", ttl)
			}
		}
		if _, ok, _ := s.Get(ctx, "k"); ok {
			t.Fatal("rejected Set stored a key")
		}
	})

	t.Run("Expiry", func(t *testing.T) {
		s := newStore(t)
		if err := s.Set(ctx, "k", []byte("v"), 2*time.Second); err != nil {
			t.Fatal(err)
		}
		h.Advance(time.Second)
		if _, ok, _ := s.Get(ctx, "k"); !ok {
			t.Fatal("expired too early")
		}
		h.Advance(1500 * time.Millisecond)
		if _, ok, _ := s.Get(ctx, "k"); ok {
			t.Fatal("not expired after ttl")
		}
	})

	t.Run("Overwrite", func(t *testing.T) {
		s := newStore(t)
		_ = s.Set(ctx, "k", []byte("a"), time.Second)
		_ = s.Set(ctx, "k", []byte("b"), time.Minute)
		h.Advance(2 * time.Second)
		got, ok, _ := s.Get(ctx, "k")
		if !ok || string(got) != "b" {
			t.Fatalf("Get = %q, %v; want b (new ttl applies)", got, ok)
		}
	})

	t.Run("TryLock", func(t *testing.T) {
		s := newStore(t)
		rel1, ok, err := s.TryLock(ctx, "lock", time.Minute)
		if err != nil || !ok || rel1 == nil {
			t.Fatalf("first TryLock = %v, %v", ok, err)
		}
		rel2, ok, err := s.TryLock(ctx, "lock", time.Minute)
		if err != nil || ok {
			t.Fatalf("second TryLock = %v, %v; want not acquired", ok, err)
		}
		if rel2 == nil {
			t.Fatal("release func must be non-nil even when not acquired")
		}
		rel2() // no-op
		if _, ok, _ := s.TryLock(ctx, "lock", time.Minute); ok {
			t.Fatal("no-op release freed someone else's lock")
		}
		rel1()
		rel1() // second call is harmless
		rel3, ok, err := s.TryLock(ctx, "lock", time.Minute)
		if err != nil || !ok {
			t.Fatalf("TryLock after release = %v, %v", ok, err)
		}
		rel3()
	})

	t.Run("TryLockExpiryAndOwnership", func(t *testing.T) {
		s := newStore(t)
		relA, ok, _ := s.TryLock(ctx, "lock", time.Second)
		if !ok {
			t.Fatal("A not acquired")
		}
		h.Advance(2 * time.Second)
		relB, ok, _ := s.TryLock(ctx, "lock", time.Minute)
		if !ok {
			t.Fatal("B not acquired after A's lock expired")
		}
		relA() // A no longer owns it: must not release B's lock
		if _, ok, _ := s.TryLock(ctx, "lock", time.Minute); ok {
			t.Fatal("stale release freed the new owner's lock")
		}
		relB()
	})

	t.Run("TryLockRejectsNonPositiveTTL", func(t *testing.T) {
		s := newStore(t)
		rel, ok, err := s.TryLock(ctx, "lock", 0)
		if err == nil || ok {
			t.Fatalf("TryLock(ttl=0) = %v, %v; want error", ok, err)
		}
		if rel == nil {
			t.Fatal("release must be non-nil")
		}
		rel()
	})

	t.Run("TryLockContended", func(t *testing.T) {
		s := newStore(t)
		var won atomic.Int32
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				if _, ok, err := s.TryLock(ctx, "contended", time.Minute); err == nil && ok {
					won.Add(1)
				}
			})
		}
		wg.Wait()
		if won.Load() != 1 {
			t.Fatalf("%d goroutines acquired the lock; want 1", won.Load())
		}
	})

	t.Run("Ping", func(t *testing.T) {
		s := newStore(t)
		if err := s.Ping(ctx); err != nil {
			t.Fatalf("Ping: %v", err)
		}
	})

	t.Run("CanceledContext", func(t *testing.T) {
		s := newStore(t)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		// Must not panic; an error is allowed but not required for the
		// in-process store.
		_, _, _ = s.Get(cctx, "k")
		_ = s.Set(cctx, "k", []byte("v"), time.Minute)
	})
}
