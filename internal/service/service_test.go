package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/cache"
	"github.com/adiq/temotes/internal/config"
	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/service"
	"github.com/adiq/temotes/internal/store/memory"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// fakeProvider serves configurable emotes and errors.
type fakeProvider struct {
	name    emote.Provider
	mu      sync.Mutex
	global  []emote.Emote
	channel map[string][]emote.Emote
	err     error
	calls   atomic.Int32
}

func (f *fakeProvider) Name() emote.Provider { return f.name }

func (f *fakeProvider) Global(context.Context) ([]emote.Emote, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.global, nil
}

func (f *fakeProvider) Channel(_ context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	es, ok := f.channel[ch.ID]
	if !ok {
		return nil, fmt.Errorf("%s: channel %s: %w", f.name, ch.ID, provider.ErrNotFound)
	}
	return es, nil
}

func (f *fakeProvider) set(fn func(*fakeProvider)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

func mkEmotes(p emote.Provider, codes ...string) []emote.Emote {
	out := make([]emote.Emote, len(codes))
	for i, c := range codes {
		out[i] = emote.Emote{ID: string(p) + "-" + c, Code: c, Provider: p, Images: []emote.Image{
			{Scale: 1, Format: emote.FormatPNG, URL: "https://cdn/" + c + "/1", Width: 28, Height: 28},
			{Scale: 2, Format: emote.FormatWEBP, Animated: true, Theme: emote.ThemeDark, URL: "https://cdn/" + c + "/2"},
		}}
	}
	return out
}

// joinCodes is a trivial encoder: codes joined by commas.
func joinCodes(es []emote.Emote) []byte {
	var b []byte
	for i, e := range es {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, e.Code...)
	}
	return b
}

var testCache = config.Cache{
	MemoryBytes:          64 << 20,
	TTLGlobalEmotes:      900 * time.Second,
	TTLChannelEmotes:     300 * time.Second,
	TTLTwitchIdentifiers: 3600 * time.Second,
	HardTTLFactor:        6,
	StaleIfError:         24 * time.Hour,
	NegativeTTL:          120 * time.Second,
}

type fixture struct {
	clk   *clock
	a, b  *fakeProvider
	svc   *service.Service
	users atomic.Int32
}

func newFixture(t *testing.T, mod func(*service.Options)) *fixture {
	t.Helper()
	f := &fixture{
		clk: &clock{now: time.Unix(1_800_000_000, 0)},
		a:   &fakeProvider{name: "aaa", global: mkEmotes("aaa", "A1", "A2", "A1"), channel: map[string][]emote.Emote{"42": mkEmotes("aaa", "Ach")}},
		b:   &fakeProvider{name: "bbb", global: mkEmotes("bbb", "B1"), channel: map[string][]emote.Emote{}},
	}
	reg, err := provider.NewRegistry(f.a, f.b)
	if err != nil {
		t.Fatal(err)
	}
	o := service.Options{
		Registry:        reg,
		Encoders:        []service.Encoder{{Name: "codes", Encode: joinCodes}},
		Cache:           testCache,
		Clock:           f.clk,
		JitterFraction:  -1,
		FailureCooldown: -1,
		Resolve: func(_ context.Context, s string) (service.User, error) {
			f.users.Add(1)
			switch s {
			case "adiq", "717013":
				return service.User{ID: "717013", Login: "adiq", DisplayName: "adiQ"}, nil
			case "boom":
				return service.User{}, errors.New("twitch down")
			}
			return service.User{}, fmt.Errorf("no user %q: %w", s, provider.ErrNotFound)
		},
	}
	if mod != nil {
		mod(&o)
	}
	svc, err := service.New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	f.svc = svc
	return f
}

func statuses(r *service.Result) string {
	var parts []string
	for i := 0; i < r.Len(); i++ {
		it := r.At(i)
		parts = append(parts, string(it.Provider)+"="+it.Status.String())
	}
	return strings.Join(parts, " ")
}

func TestEmotesStatusesAndOrder(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	enc, _ := f.svc.EncoderID("codes")

	res, err := f.svc.Emotes(ctx, service.GlobalScope(), []emote.Provider{"bbb", "aaa"})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(&res); got != "bbb=ok aaa=ok" {
		t.Fatalf("statuses %s", got)
	}
	if got := string(res.At(1).Set.Fragment(enc)); got != "A1,A2,A1" {
		t.Fatalf("fragment %q", got)
	}
	// Code index: first occurrence wins, case-sensitive.
	if e, ok := res.At(1).Set.Lookup("A1"); !ok || e.ID != "aaa-A1" || &res.At(1).Set.Emotes()[0] != e {
		t.Fatal("lookup A1")
	}
	if _, ok := res.At(1).Set.Lookup("a1"); ok {
		t.Fatal("lookup must be case-sensitive")
	}

	ch := service.ChannelScope(emote.ChannelRef{ID: "42"})
	res, _ = f.svc.Emotes(ctx, ch, []emote.Provider{"aaa", "bbb"})
	if got := statuses(&res); got != "aaa=ok bbb=not_found" {
		t.Fatalf("channel statuses %s", got)
	}
	if res.At(1).Set != nil || res.At(1).Hash() != 0 {
		t.Fatal("not_found must carry no set")
	}

	// A provider failing with nothing cached is unavailable; the other is unaffected.
	f.b.set(func(p *fakeProvider) { p.err = errors.New("503") })
	other := service.ChannelScope(emote.ChannelRef{ID: "43"})
	res, _ = f.svc.Emotes(ctx, other, []emote.Provider{"aaa", "bbb"})
	if got := statuses(&res); got != "aaa=not_found bbb=unavailable" || !res.Degraded() || res.At(1).Err == nil {
		t.Fatalf("unavailable: %s", got)
	}

	if _, err := f.svc.Emotes(ctx, service.GlobalScope(), []emote.Provider{"zzz"}); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

func TestEmotesDegradedAfterSuccess(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	provs := []emote.Provider{"aaa", "bbb"}
	res, _ := f.svc.Emotes(ctx, service.GlobalScope(), provs)
	h := res.At(0).Hash()

	f.a.set(func(p *fakeProvider) { p.err = errors.New("upstream 503") })
	// Past soft: stale is served, a background refresh fails, status stays ok.
	f.clk.Advance(1000 * time.Second)
	res, _ = f.svc.Emotes(ctx, service.GlobalScope(), provs)
	if got := statuses(&res); got != "aaa=ok bbb=ok" || !res.At(0).Meta.Stale {
		t.Fatalf("stale: %s %+v", got, res.At(0).Meta)
	}
	// Past hard (6×900s): the synchronous load fails, stale-if-error serves the old set.
	f.clk.Advance(6 * 900 * time.Second)
	res, _ = f.svc.Emotes(ctx, service.GlobalScope(), provs)
	if got := statuses(&res); !strings.HasPrefix(got, "aaa=degraded") {
		t.Fatalf("degraded: %s", got)
	}
	if res.At(0).Set == nil || res.At(0).Hash() != h || !res.Degraded() {
		t.Fatal("degraded must serve the previous set")
	}
	// Recovery.
	f.a.set(func(p *fakeProvider) { p.err = nil; p.global = mkEmotes("aaa", "A3") })
	res, _ = f.svc.Emotes(ctx, service.GlobalScope(), provs)
	if got := statuses(&res); got != "aaa=ok bbb=ok" || res.At(0).Hash() == h {
		t.Fatalf("recovered: %s", got)
	}
}

func TestEmotesFastPathAndConcurrency(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	provs := []emote.Provider{"aaa", "bbb"}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if _, err := f.svc.Emotes(ctx, service.GlobalScope(), provs); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if a, b := f.a.calls.Load(), f.b.calls.Load(); a != 1 || b != 1 {
		t.Fatalf("loads deduplicated per set: a=%d b=%d", a, b)
	}
	res, _ := f.svc.Emotes(ctx, service.GlobalScope(), provs)
	if res.At(0).Meta.Source != cache.SourceMemory || res.At(1).Meta.Source != cache.SourceMemory {
		t.Fatalf("hot path sources %v %v", res.At(0).Meta.Source, res.At(1).Meta.Source)
	}
}

func TestSharedTierRoundTrip(t *testing.T) {
	st := memory.New()
	t.Cleanup(func() { _ = st.Close() })
	f1 := newFixture(t, func(o *service.Options) { o.Store = st })
	ctx := context.Background()
	r1, _ := f1.svc.Emotes(ctx, service.GlobalScope(), []emote.Provider{"aaa"})

	// A second replica reads the set from the store, rebuilding fragments,
	// hash and index from the compact encoding.
	f2 := newFixture(t, func(o *service.Options) { o.Store = st })
	r2, _ := f2.svc.Emotes(ctx, service.GlobalScope(), []emote.Provider{"aaa"})
	if f2.a.calls.Load() != 0 {
		t.Fatal("replica 2 called the provider instead of reading the store")
	}
	if r2.At(0).Meta.Source != cache.SourceStore {
		t.Fatalf("source %v", r2.At(0).Meta.Source)
	}
	s1, s2 := r1.At(0).Set, r2.At(0).Set
	if s1.Hash() != s2.Hash() || string(s1.Fragment(0)) != string(s2.Fragment(0)) {
		t.Fatal("decoded set differs")
	}
	if fmt.Sprint(s1.Emotes()) != fmt.Sprint(s2.Emotes()) {
		t.Fatalf("emotes differ:\n%v\n%v", s1.Emotes(), s2.Emotes())
	}
	if _, ok := s2.Lookup("A2"); !ok {
		t.Fatal("index not rebuilt")
	}
}

func TestResolveChannel(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	for _, in := range []string{"adiq", "ADIQ", "Adiq"} {
		u, err := f.svc.ResolveChannel(ctx, in)
		if err != nil || u.ID != "717013" || u.Platform != emote.PlatformTwitch {
			t.Fatalf("%s: %+v %v", in, u, err)
		}
	}
	if n := f.users.Load(); n != 1 {
		t.Fatalf("login lookups not cached case-insensitively: %d calls", n)
	}
	for _, in := range []string{"717013", "0717013"} {
		if u, err := f.svc.ResolveChannel(ctx, in); err != nil || u.Login != "adiq" {
			t.Fatalf("%s: %+v %v", in, u, err)
		}
	}
	if n := f.users.Load(); n != 2 {
		t.Fatalf("id lookups: %d calls", n)
	}
	// Unknown users are negatively cached.
	for range 3 {
		if _, err := f.svc.ResolveChannel(ctx, "nobody"); !service.IsNotFound(err) {
			t.Fatalf("nobody: %v", err)
		}
	}
	if n := f.users.Load(); n != 3 {
		t.Fatalf("negative caching: %d calls", n)
	}
	// Junk never reaches the resolver.
	for _, in := range []string{"", "a b", "../x", strings.Repeat("a", 26), "+1", "-5"} {
		if _, err := f.svc.ResolveChannel(ctx, in); !service.IsNotFound(err) {
			t.Fatalf("%q: %v", in, err)
		}
	}
	if n := f.users.Load(); n != 3 {
		t.Fatalf("invalid input reached the resolver: %d calls", n)
	}
	// Upstream errors are not "not found" and are not cached.
	if _, err := f.svc.ResolveChannel(ctx, "boom"); err == nil || service.IsNotFound(err) {
		t.Fatalf("boom: %v", err)
	}
}

func TestParseLegacyID(t *testing.T) {
	for in, want := range map[string]string{"717013": "717013", "0717013": "717013", "+5": "5", "-5": "-5", "007": "7"} {
		if got, ok := service.ParseLegacyID(in); !ok || got != want {
			t.Errorf("%q: %q %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "0", "00", "adiq", "1e3", "99999999999999999999"} {
		if got, ok := service.ParseLegacyID(in); ok {
			t.Errorf("%q: unexpectedly an id (%q)", in, got)
		}
	}
}

func TestWarmer(t *testing.T) {
	f := newFixture(t, nil)
	ticks := make(chan time.Time)
	waits := make(chan time.Duration, 16)
	refreshed := make(chan emote.Provider, 16)
	f.svc.StartWarmer(service.WarmOptions{
		After: func(d time.Duration) <-chan time.Time {
			waits <- d
			return ticks
		},
		OnRefresh: func(p emote.Provider, err error) {
			if err != nil {
				t.Errorf("refresh %s: %v", p, err)
			}
			refreshed <- p
		},
	})
	got := map[emote.Provider]bool{<-refreshed: true, <-refreshed: true}
	if !got["aaa"] || !got["bbb"] {
		t.Fatalf("initial refresh: %v", got)
	}
	if d := <-waits; d != 720*time.Second { // 0.8 × 900s
		t.Fatalf("next refresh in %v", d)
	}
	if f.a.calls.Load() != 1 {
		t.Fatalf("calls %d", f.a.calls.Load())
	}
	// Requests are served from memory without loading.
	if res, _ := f.svc.Emotes(context.Background(), service.GlobalScope(), []emote.Provider{"aaa"}); res.At(0).Meta.Source != cache.SourceMemory {
		t.Fatal("warmed set not in memory")
	}
	f.clk.Advance(720 * time.Second)
	ticks <- time.Time{}
	<-refreshed
	<-refreshed
	if f.a.calls.Load() != 2 {
		t.Fatalf("calls after tick %d", f.a.calls.Load())
	}
	<-waits
	f.svc.StopWarmer()
	f.svc.StopWarmer() // idempotent
}

func TestResponseCache(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	rc, err := service.NewResponseCache(1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	builds := 0
	build := func() []byte { builds++; return []byte(fmt.Sprintf(`["%d"]`, builds)) }
	res, _ := f.svc.Emotes(ctx, service.GlobalScope(), []emote.Provider{"aaa", "bbb"})
	k := service.KeyFor("t", 0, service.GlobalScope(), 0, &res)
	r1, _ := rc.Get(ctx, k, build)
	r2, _ := rc.Get(ctx, k, build)
	if builds != 1 || r1 != r2 || r1.ETag == "" || r1.ETag[0] != '"' {
		t.Fatalf("builds=%d etag=%q", builds, r1.ETag)
	}
	x1, x2, y := service.ETag([]byte("x")), service.ETag([]byte("x")), service.ETag([]byte("y"))
	if x1 != x2 || x1 == y {
		t.Fatal("ETag must be content-derived")
	}
	// A changed set changes the key.
	f.a.set(func(p *fakeProvider) { p.global = mkEmotes("aaa", "Z") })
	f.clk.Advance(901 * time.Second)
	_, _ = f.svc.Emotes(ctx, service.GlobalScope(), []emote.Provider{"aaa", "bbb"}) // stale; refresh in background
	deadline := time.Now().Add(5 * time.Second)
	for {
		res2, _ := f.svc.Emotes(ctx, service.GlobalScope(), []emote.Provider{"aaa", "bbb"})
		k2 := service.KeyFor("t", 0, service.GlobalScope(), 0, &res2)
		if k2 != k {
			if k2.Hash[1] != k.Hash[1] {
				t.Fatal("unchanged set changed hash")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("refreshed set never showed up")
		}
		time.Sleep(time.Millisecond)
	}
}
