package cache

import (
	"context"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/adiq/temotes/internal/store/redis"
)

// TestOverRedisStore runs two replicas against miniredis through the real
// rueidis-backed store, including a compressed payload and a Redis outage.
func TestOverRedisStore(t *testing.T) {
	mr := miniredis.RunT(t)
	newReplica := func() (*Cache[string], *countingObserver) {
		s, err := redis.New(redis.Config{Addr: mr.Addr()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		obs := &countingObserver{}
		c, err := New(Options[string]{Store: s, Codec: stringCodec{}, Namespace: "emotes:", Observer: obs})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c, obs
	}
	a, _ := newReplica()
	b, obsB := newReplica()
	ctx := context.Background()
	big := strings.Repeat("emote;", 1000)
	if _, _, err := a.Get(ctx, "global", pol, func(context.Context) (string, error) { return big, nil }); err != nil {
		t.Fatal(err)
	}
	raw, err := mr.Get(redis.DefaultKeyPrefix + "emotes:global")
	if err != nil || raw[1]&flagCompressed == 0 {
		t.Fatalf("raw redis value: len=%d err=%v", len(raw), err)
	}
	if ttl := mr.TTL(redis.DefaultKeyPrefix + "emotes:global"); ttl != pol.Hard+pol.StaleIfError {
		t.Fatalf("redis ttl = %v; want %v", ttl, pol.Hard+pol.StaleIfError)
	}
	v, m, err := b.Get(ctx, "global", pol, func(context.Context) (string, error) { return "", ErrNotFound })
	if err != nil || v != big || m.Source != SourceStore {
		t.Fatalf("replica b: len=%d %+v %v", len(v), m, err)
	}

	// Redis goes away: new keys still load, cached keys still serve.
	mr.Close()
	if v, m, err := b.Get(ctx, "global", pol, notFoundLoader); err != nil || v != big || m.Source != SourceMemory {
		t.Fatalf("cached during outage: %+v %v", m, err)
	}
	if v, m, err := b.Get(ctx, "channel:1", pol, func(context.Context) (string, error) { return "fresh", nil }); err != nil || v != "fresh" || m.Source != SourceUpstream {
		t.Fatalf("load during outage: %q %+v %v", v, m, err)
	}
	if obsB.storeErrs.Load() == 0 {
		t.Fatal("outage not observed")
	}
}

func notFoundLoader(context.Context) (string, error) { return "", ErrNotFound }
