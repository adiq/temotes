package cache

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/adiq/temotes/internal/store/memory"
)

func benchCache(b *testing.B, withStore bool) *Cache[string] {
	b.Helper()
	opts := Options[string]{Codec: stringCodec{}}
	if withStore {
		s := memory.NewWithOptions(memory.Options{JanitorInterval: -1})
		b.Cleanup(func() { _ = s.Close() })
		opts.Store = s
	}
	c, err := New(opts)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = c.Close() })
	return c
}

var benchLoad Loader[string] = func(context.Context) (string, error) { return "value", nil }

func BenchmarkGetMemoryHit(b *testing.B) {
	c := benchCache(b, false)
	ctx := context.Background()
	if _, _, err := c.Get(ctx, "key", pol, benchLoad); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, m, err := c.Get(ctx, "key", pol, benchLoad); err != nil || m.Source != SourceMemory {
			b.Fatal(m, err)
		}
	}
}

func BenchmarkGetMemoryHitParallel(b *testing.B) {
	c := benchCache(b, false)
	ctx := context.Background()
	keys := make([]string, 1024)
	for i := range keys {
		keys[i] = "key-" + strconv.Itoa(i)
		if _, _, err := c.Get(ctx, keys[i], pol, benchLoad); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if _, _, err := c.Get(ctx, keys[i&1023], pol, benchLoad); err != nil {
				b.Error(err)
				return
			}
			i++
		}
	})
}

// BenchmarkGetStoreHit measures a hot-tier miss answered by the shared tier
// (in-process memory store, so this is decode + promote cost, not network).
func BenchmarkGetStoreHit(b *testing.B) {
	for _, size := range []int{256, 16 << 10} {
		b.Run(strconv.Itoa(size)+"B", func(b *testing.B) {
			c := benchCache(b, true)
			ctx := context.Background()
			val := strings.Repeat("x", size)
			load := func(context.Context) (string, error) { return val, nil }
			if _, _, err := c.Get(ctx, "key", pol, load); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				c.mem.Invalidate("key")
				if _, m, err := c.Get(ctx, "key", pol, load); err != nil || m.Source != SourceStore {
					b.Fatal(m, err)
				}
			}
		})
	}
}
