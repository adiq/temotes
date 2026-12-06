package memory_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/store"
	"github.com/adiq/temotes/internal/store/memory"
	"github.com/adiq/temotes/internal/store/storetest"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestConformance(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	storetest.Run(t, storetest.Harness{
		New: func(t *testing.T) store.Store {
			return memory.NewWithOptions(memory.Options{Now: clk.Now, JanitorInterval: -1})
		},
		Advance: clk.Advance,
	})
}

func TestSweep(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	s := memory.NewWithOptions(memory.Options{Now: clk.Now, JanitorInterval: 5 * time.Millisecond})
	defer s.Close()
	ctx := context.Background()
	_ = s.Set(ctx, "a", []byte("1"), time.Second)
	_ = s.Set(ctx, "b", []byte("2"), time.Hour)
	clk.Advance(2 * time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for s.Len() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("janitor did not sweep; len=%d", s.Len())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestClosed(t *testing.T) {
	s := memory.New()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal("second Close:", err)
	}
	ctx := context.Background()
	if _, _, err := s.Get(ctx, "k"); err == nil {
		t.Fatal("Get after Close: want error")
	}
	if err := s.Set(ctx, "k", nil, time.Second); err == nil {
		t.Fatal("Set after Close: want error")
	}
	if err := s.Ping(ctx); err == nil {
		t.Fatal("Ping after Close: want error")
	}
}
