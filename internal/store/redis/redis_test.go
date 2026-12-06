package redis_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/adiq/temotes/internal/store"
	"github.com/adiq/temotes/internal/store/redis"
	"github.com/adiq/temotes/internal/store/storetest"
)

func newStore(t *testing.T, mr *miniredis.Miniredis, cfg redis.Config) *redis.Store {
	t.Helper()
	cfg.Addr = mr.Addr()
	s, err := redis.New(cfg)
	if err != nil {
		t.Fatalf("redis.New: %v", err)
	}
	return s
}

func TestConformance(t *testing.T) {
	var mr *miniredis.Miniredis
	storetest.Run(t, storetest.Harness{
		New: func(t *testing.T) store.Store {
			mr = miniredis.RunT(t)
			return newStore(t, mr, redis.Config{})
		},
		Advance: func(d time.Duration) { mr.FastForward(d) },
	})
}

func TestKeyPrefixAndDB(t *testing.T) {
	mr := miniredis.RunT(t)
	ctx := context.Background()

	s := newStore(t, mr, redis.Config{})
	defer s.Close()
	if err := s.Set(ctx, "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, err := mr.Get(redis.DefaultKeyPrefix + "k"); err != nil || got != "v" {
		t.Fatalf("raw key = %q, %v; want default prefix applied", got, err)
	}
	if ttl := mr.TTL(redis.DefaultKeyPrefix + "k"); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("ttl = %v; want (0, 1m]", ttl)
	}

	s2 := newStore(t, mr, redis.Config{KeyPrefix: "other:", DB: 3})
	defer s2.Close()
	if err := s2.Set(ctx, "k", []byte("w"), time.Minute); err != nil {
		t.Fatal(err)
	}
	mr.Select(3)
	if got, err := mr.Get("other:k"); err != nil || got != "w" {
		t.Fatalf("db3 raw key = %q, %v", got, err)
	}
	mr.Select(0)
	if _, ok, _ := s2.Get(ctx, "missing"); ok {
		t.Fatal("unexpected hit")
	}
}

func TestBinarySafe(t *testing.T) {
	mr := miniredis.RunT(t)
	s := newStore(t, mr, redis.Config{})
	defer s.Close()
	ctx := context.Background()
	val := make([]byte, 256)
	for i := range val {
		val[i] = byte(i)
	}
	if err := s.Set(ctx, "bin", val, time.Minute); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Get(ctx, "bin")
	if err != nil || !ok || string(got) != string(val) {
		t.Fatalf("binary round trip failed: ok=%v err=%v", ok, err)
	}
}

func TestSubMillisecondTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	s := newStore(t, mr, redis.Config{})
	defer s.Close()
	if err := s.Set(context.Background(), "k", []byte("v"), time.Microsecond); err != nil {
		t.Fatalf("sub-ms ttl must round up, got %v", err)
	}
}

func TestAuth(t *testing.T) {
	mr := miniredis.RunT(t)
	mr.RequireUserAuth("app", "secret")
	if _, err := redis.New(redis.Config{Addr: mr.Addr(), Username: "app", Password: "wrong"}); err == nil {
		t.Fatal("want auth error")
	}
	s := newStore(t, mr, redis.Config{Username: "app", Password: "secret"})
	defer s.Close()
	if err := s.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOutage(t *testing.T) {
	mr := miniredis.RunT(t)
	s := newStore(t, mr, redis.Config{CommandTimeout: 200 * time.Millisecond})
	defer s.Close()
	ctx := context.Background()
	mr.Close()

	start := time.Now()
	if _, _, err := s.Get(ctx, "k"); err == nil {
		t.Fatal("Get during outage: want error")
	}
	if err := s.Set(ctx, "k", []byte("v"), time.Second); err == nil {
		t.Fatal("Set during outage: want error")
	}
	if err := s.Ping(ctx); err == nil {
		t.Fatal("Ping during outage: want error")
	}
	if rel, ok, err := s.TryLock(ctx, "l", time.Second); err == nil || ok {
		t.Fatalf("TryLock during outage = %v, %v; want error", ok, err)
	} else {
		rel()
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("outage calls took %v; want bounded by timeouts", d)
	}
}

func TestNewErrors(t *testing.T) {
	if _, err := redis.New(redis.Config{}); err == nil {
		t.Fatal("want error for empty Addr")
	}
	if _, err := redis.New(redis.Config{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond}); err == nil {
		t.Fatal("want error for unreachable server")
	}
}
