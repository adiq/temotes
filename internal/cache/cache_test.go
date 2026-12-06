package cache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/store"
	"github.com/adiq/temotes/internal/store/memory"
)

// ---- helpers ---------------------------------------------------------------

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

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

type stringCodec struct{}

func (stringCodec) Encode(s string) ([]byte, error) { return []byte(s), nil }
func (stringCodec) Decode(b []byte) (string, error) { return string(b), nil }

// fakeLoader returns "v<n>" on call n unless err is set.
type fakeLoader struct {
	calls   atomic.Int32
	mu      sync.Mutex
	err     error
	gate    chan struct{} // if non-nil, each call blocks until it is closed
	entered chan struct{}
}

func (l *fakeLoader) setErr(err error) {
	l.mu.Lock()
	l.err = err
	l.mu.Unlock()
}

func (l *fakeLoader) load(ctx context.Context) (string, error) {
	n := l.calls.Add(1)
	if l.entered != nil {
		select {
		case l.entered <- struct{}{}:
		default:
		}
	}
	if l.gate != nil {
		select {
		case <-l.gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	l.mu.Lock()
	err := l.err
	l.mu.Unlock()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v%d", n), nil
}

type countingObserver struct {
	NopObserver
	hits, negHits, misses, staleOK, staleErr, refreshOK, refreshFail, storeErrs atomic.Int32
	skips                                                                       [4]atomic.Int32
}

func (o *countingObserver) Hit(Source)         { o.hits.Add(1) }
func (o *countingObserver) NegativeHit(Source) { o.negHits.Add(1) }
func (o *countingObserver) Miss()              { o.misses.Add(1) }
func (o *countingObserver) StaleServed(upstreamFailed bool) {
	if upstreamFailed {
		o.staleErr.Add(1)
	} else {
		o.staleOK.Add(1)
	}
}
func (o *countingObserver) RefreshDone(ok bool) {
	if ok {
		o.refreshOK.Add(1)
	} else {
		o.refreshFail.Add(1)
	}
}
func (o *countingObserver) RefreshSkipped(r SkipReason) { o.skips[r].Add(1) }
func (o *countingObserver) StoreError(string, error)    { o.storeErrs.Add(1) }

// failingStore errors on every call.
type failingStore struct{ calls atomic.Int32 }

var errStoreDown = errors.New("store down")

func (f *failingStore) Get(context.Context, string) ([]byte, bool, error) {
	f.calls.Add(1)
	return nil, false, errStoreDown
}
func (f *failingStore) Set(context.Context, string, []byte, time.Duration) error {
	f.calls.Add(1)
	return errStoreDown
}
func (f *failingStore) Delete(context.Context, string) error { f.calls.Add(1); return errStoreDown }
func (f *failingStore) TryLock(context.Context, string, time.Duration) (func(), bool, error) {
	f.calls.Add(1)
	return func() {}, false, errStoreDown
}
func (f *failingStore) Ping(context.Context) error { return errStoreDown }
func (f *failingStore) Close() error               { return nil }

var _ store.Store = (*failingStore)(nil)

var pol = Policy{Soft: 10 * time.Second, Hard: 60 * time.Second, StaleIfError: 120 * time.Second, Negative: 30 * time.Second}

type env struct {
	clk   *fakeClock
	obs   *countingObserver
	store *memory.Store
	c     *Cache[string]
}

func newEnv(t *testing.T, withStore bool, mod ...func(*Options[string])) *env {
	t.Helper()
	e := &env{clk: newClock(), obs: &countingObserver{}}
	opts := Options[string]{
		Codec:          stringCodec{},
		Clock:          e.clk,
		Observer:       e.obs,
		JitterFraction: -1,
	}
	if withStore {
		e.store = memory.NewWithOptions(memory.Options{Now: e.clk.Now, JanitorInterval: -1})
		t.Cleanup(func() { _ = e.store.Close() })
		opts.Store = e.store
	}
	for _, m := range mod {
		m(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	e.c = c
	return e
}

// replica builds a second cache sharing e's store and clock.
func (e *env) replica(t *testing.T, mod ...func(*Options[string])) (*Cache[string], *countingObserver) {
	t.Helper()
	obs := &countingObserver{}
	opts := Options[string]{
		Store: e.store, Codec: stringCodec{}, Clock: e.clk, Observer: obs, JitterFraction: -1,
	}
	for _, m := range mod {
		m(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, obs
}

// waitRefreshes waits until no background refresh is running.
func waitRefreshes[T any](t *testing.T, c *Cache[T]) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(c.sem) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("background refreshes did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func mustGet(t *testing.T, c *Cache[string], key string, p Policy, l *fakeLoader) (string, Meta) {
	t.Helper()
	v, m, err := c.Get(context.Background(), key, p, l.load)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	return v, m
}

// ---- tests ------------------------------------------------------------------

func TestFreshStaleExpired(t *testing.T) {
	for _, withStore := range []bool{false, true} {
		t.Run(fmt.Sprintf("store=%v", withStore), func(t *testing.T) {
			e := newEnv(t, withStore)
			l := &fakeLoader{}

			v, m := mustGet(t, e.c, "k", pol, l)
			if v != "v1" || m.Source != SourceUpstream || m.Stale || m.Age != 0 {
				t.Fatalf("cold: %q %+v", v, m)
			}

			e.clk.Advance(5 * time.Second)
			v, m = mustGet(t, e.c, "k", pol, l)
			if v != "v1" || m.Source != SourceMemory || m.Stale || m.Age != 5*time.Second {
				t.Fatalf("fresh: %q %+v", v, m)
			}

			e.clk.Advance(10 * time.Second) // age 15s: stale
			v, m = mustGet(t, e.c, "k", pol, l)
			if v != "v1" || !m.Stale || m.Source != SourceMemory || m.UpstreamErr != nil {
				t.Fatalf("stale: %q %+v", v, m)
			}
			waitRefreshes(t, e.c)
			if n := l.calls.Load(); n != 2 {
				t.Fatalf("loader calls after stale read = %d; want 2", n)
			}
			v, m = mustGet(t, e.c, "k", pol, l)
			if v != "v2" || m.Stale || m.Source != SourceMemory {
				t.Fatalf("after refresh: %q %+v", v, m)
			}
			if e.obs.refreshOK.Load() != 1 {
				t.Fatalf("refreshOK = %d", e.obs.refreshOK.Load())
			}

			e.clk.Advance(61 * time.Second) // past Hard: synchronous load
			v, m = mustGet(t, e.c, "k", pol, l)
			if v != "v3" || m.Source != SourceUpstream || m.Stale {
				t.Fatalf("expired: %q %+v", v, m)
			}
			if n := l.calls.Load(); n != 3 {
				t.Fatalf("loader calls = %d; want 3", n)
			}
		})
	}
}

func TestColdKeySingleLoad(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	const n = 64
	var wg sync.WaitGroup
	results := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			results[i], _, errs[i] = e.c.Get(context.Background(), "cold", pol, l.load)
		})
	}
	<-l.entered
	time.Sleep(20 * time.Millisecond) // let the rest pile up on the singleflight
	close(l.gate)
	wg.Wait()
	if c := l.calls.Load(); c != 1 {
		t.Fatalf("loader called %d times; want 1", c)
	}
	for i := range n {
		if errs[i] != nil || results[i] != "v1" {
			t.Fatalf("goroutine %d: %q, %v", i, results[i], errs[i])
		}
	}
}

func TestStaleSingleBackgroundRefresh(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	e.clk.Advance(20 * time.Second)

	l.gate = make(chan struct{})
	const n = 64
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			v, m, err := e.c.Get(context.Background(), "k", pol, l.load)
			if err != nil || v != "v1" || !m.Stale {
				t.Errorf("stale read: %q %+v %v", v, m, err)
			}
		})
	}
	wg.Wait()
	close(l.gate)
	waitRefreshes(t, e.c)
	if c := l.calls.Load(); c != 2 {
		t.Fatalf("loader calls = %d; want 2 (1 cold + 1 refresh)", c)
	}
	if v, m := mustGet(t, e.c, "k", pol, l); v != "v2" || m.Stale {
		t.Fatalf("after refresh: %q %+v", v, m)
	}
}

func TestStaleIfError(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	boom := errors.New("upstream 503")
	l.setErr(boom)

	e.clk.Advance(90 * time.Second) // past Hard (60s), within Hard+SIE (180s)
	v, m, err := e.c.Get(context.Background(), "k", pol, l.load)
	if err != nil || v != "v1" || !m.Stale || !errors.Is(m.UpstreamErr, boom) || m.Source != SourceMemory {
		t.Fatalf("stale-if-error: %q %+v %v", v, m, err)
	}
	if e.obs.staleErr.Load() != 1 {
		t.Fatalf("staleErr = %d", e.obs.staleErr.Load())
	}

	e.clk.Advance(100 * time.Second) // age 190s > 180s
	_, _, err = e.c.Get(context.Background(), "k", pol, l.load)
	if !errors.Is(err, boom) {
		t.Fatalf("past stale-if-error window: err = %v; want %v", err, boom)
	}
}

func TestStaleIfErrorFromStore(t *testing.T) {
	// The hot tier lost the entry; the store copy (kept for Hard+SIE) serves.
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	e.c.mem.Invalidate("k")
	l.setErr(errors.New("down"))
	e.clk.Advance(90 * time.Second)
	v, m, err := e.c.Get(context.Background(), "k", pol, l.load)
	if err != nil || v != "v1" || !m.Stale || m.UpstreamErr == nil || m.Source != SourceStore {
		t.Fatalf("got %q %+v %v", v, m, err)
	}
}

func TestNegativeCaching(t *testing.T) {
	for _, withStore := range []bool{false, true} {
		t.Run(fmt.Sprintf("store=%v", withStore), func(t *testing.T) {
			e := newEnv(t, withStore)
			l := &fakeLoader{}
			l.setErr(fmt.Errorf("channel 42: %w", ErrNotFound))

			v, m, err := e.c.Get(context.Background(), "k", pol, l.load)
			if err != nil || v != "" || !m.NotFound || m.Source != SourceUpstream {
				t.Fatalf("first: %q %+v %v", v, m, err)
			}
			e.clk.Advance(20 * time.Second)
			v, m, err = e.c.Get(context.Background(), "k", pol, l.load)
			if err != nil || v != "" || !m.NotFound || m.Source != SourceMemory {
				t.Fatalf("negative hit: %q %+v %v", v, m, err)
			}
			if l.calls.Load() != 1 || e.obs.negHits.Load() != 1 {
				t.Fatalf("calls=%d negHits=%d", l.calls.Load(), e.obs.negHits.Load())
			}

			e.clk.Advance(11 * time.Second) // past Negative (30s)
			l.setErr(nil)
			v, m = mustGet(t, e.c, "k", pol, l)
			if v != "v2" || m.NotFound || m.Source != SourceUpstream {
				t.Fatalf("after negative expiry: %q %+v", v, m)
			}
		})
	}
}

func TestNegativeFromStoreAndCustomIsNotFound(t *testing.T) {
	sentinel := errors.New("no such channel")
	isNF := func(o *Options[string]) { o.IsNotFound = func(err error) bool { return errors.Is(err, sentinel) } }
	e := newEnv(t, true, isNF)
	l := &fakeLoader{}
	l.setErr(sentinel)
	if _, m, err := e.c.Get(context.Background(), "k", pol, l.load); err != nil || !m.NotFound {
		t.Fatalf("%+v %v", m, err)
	}
	b, obs := e.replica(t, isNF)
	if _, m, err := b.Get(context.Background(), "k", pol, l.load); err != nil || !m.NotFound || m.Source != SourceStore {
		t.Fatalf("replica: %+v %v", m, err)
	}
	if l.calls.Load() != 1 || obs.negHits.Load() != 1 {
		t.Fatalf("calls=%d", l.calls.Load())
	}
}

func TestNegativeDisabled(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	l.setErr(ErrNotFound)
	p := pol
	p.Negative = 0
	for range 2 {
		if _, m, err := e.c.Get(context.Background(), "k", p, l.load); err != nil || !m.NotFound {
			t.Fatalf("%+v %v", m, err)
		}
	}
	if l.calls.Load() != 2 {
		t.Fatalf("calls = %d; want 2 (no negative caching)", l.calls.Load())
	}

	// A value that disappears upstream is dropped from both tiers rather
	// than served stale.
	l.setErr(nil)
	mustGet(t, e.c, "gone", p, l)
	e.clk.Advance(70 * time.Second)
	l.setErr(ErrNotFound)
	if _, m, err := e.c.Get(context.Background(), "gone", p, l.load); err != nil || !m.NotFound {
		t.Fatalf("%+v %v", m, err)
	}
	if _, ok, _ := e.store.Get(context.Background(), "gone"); ok {
		t.Fatal("store still holds a value upstream reported gone")
	}
}

func TestFailureCooldown(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	boom := errors.New("boom")
	l.setErr(boom)

	_, _, err := e.c.Get(context.Background(), "k", pol, l.load)
	if !errors.Is(err, boom) || errors.Is(err, ErrCooldown) {
		t.Fatalf("first err = %v", err)
	}
	_, _, err = e.c.Get(context.Background(), "k", pol, l.load)
	if !errors.Is(err, boom) || !errors.Is(err, ErrCooldown) {
		t.Fatalf("cooldown err = %v; want ErrCooldown wrapping boom", err)
	}
	if l.calls.Load() != 1 {
		t.Fatalf("loader called during cooldown: %d", l.calls.Load())
	}

	e.clk.Advance(6 * time.Second)
	l.setErr(nil)
	if v, _ := mustGet(t, e.c, "k", pol, l); v != "v2" {
		t.Fatalf("after cooldown: %q", v)
	}
	// A failure is not cached: no cooldown entry remains after success.
	if _, ok := e.c.coolingDown("k"); ok {
		t.Fatal("cooldown not cleared by success")
	}
}

func TestCooldownServesStaleAndSkipsRefresh(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	e.clk.Advance(70 * time.Second) // past Hard
	l.setErr(errors.New("down"))
	if v, m := mustGet(t, e.c, "k", pol, l); v != "v1" || m.UpstreamErr == nil {
		t.Fatalf("%q %+v", v, m)
	}
	v, m := mustGet(t, e.c, "k", pol, l)
	if v != "v1" || !errors.Is(m.UpstreamErr, ErrCooldown) || l.calls.Load() != 2 {
		t.Fatalf("cooldown: %q %+v calls=%d", v, m, l.calls.Load())
	}
}

func TestBackgroundRefreshSkippedDuringCooldown(t *testing.T) {
	e := newEnv(t, false)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	e.clk.Advance(15 * time.Second)
	l.setErr(errors.New("down"))
	mustGet(t, e.c, "k", pol, l) // stale → refresh fails → cooldown
	waitRefreshes(t, e.c)
	if e.obs.refreshFail.Load() != 1 {
		t.Fatalf("refreshFail = %d", e.obs.refreshFail.Load())
	}
	e.clk.Advance(2 * time.Second) // past RefreshRetryInterval, inside cooldown
	mustGet(t, e.c, "k", pol, l)
	waitRefreshes(t, e.c)
	if l.calls.Load() != 2 || e.obs.skips[SkipCooldown].Load() != 1 {
		t.Fatalf("calls=%d skipCooldown=%d", l.calls.Load(), e.obs.skips[SkipCooldown].Load())
	}
}

func TestStoreOutage(t *testing.T) {
	fs := &failingStore{}
	e := newEnv(t, false, func(o *Options[string]) { o.Store = fs })
	l := &fakeLoader{}
	v, m := mustGet(t, e.c, "k", pol, l)
	if v != "v1" || m.Source != SourceUpstream {
		t.Fatalf("%q %+v", v, m)
	}
	v, m = mustGet(t, e.c, "k", pol, l)
	if v != "v1" || m.Source != SourceMemory {
		t.Fatalf("%q %+v", v, m)
	}
	// Stale: the refresh lock errors, but the refresh still runs.
	e.clk.Advance(15 * time.Second)
	mustGet(t, e.c, "k", pol, l)
	waitRefreshes(t, e.c)
	if l.calls.Load() != 2 {
		t.Fatalf("refresh did not run during store outage: calls=%d", l.calls.Load())
	}
	if e.obs.storeErrs.Load() == 0 {
		t.Fatal("store errors not observed")
	}
	if err := e.c.Invalidate(context.Background(), "k"); err == nil {
		t.Fatal("Invalidate should surface the store error")
	}
	if _, ok := e.c.mem.GetIfPresent("k"); ok {
		t.Fatal("Invalidate did not clear memory despite store error")
	}
}

func TestPromotionFromStore(t *testing.T) {
	e := newEnv(t, true)
	la := &fakeLoader{}
	mustGet(t, e.c, "k", pol, la)

	b, obs := e.replica(t)
	lb := &fakeLoader{}
	e.clk.Advance(3 * time.Second)
	v, m := mustGet(t, b, "k", pol, lb)
	if v != "v1" || m.Source != SourceStore || m.Age != 3*time.Second {
		t.Fatalf("store hit: %q %+v", v, m)
	}
	v, m = mustGet(t, b, "k", pol, lb)
	if v != "v1" || m.Source != SourceMemory {
		t.Fatalf("promoted: %q %+v", v, m)
	}
	if lb.calls.Load() != 0 || obs.hits.Load() != 2 {
		t.Fatalf("replica loader calls=%d hits=%d", lb.calls.Load(), obs.hits.Load())
	}
}

func TestCrossReplicaRefreshLock(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	b, obs := e.replica(t)
	lb := &fakeLoader{}
	mustGet(t, b, "k", pol, lb) // b now has v1 in memory

	// Another replica holds the refresh lock.
	release, ok, err := e.store.TryLock(context.Background(), "lock:k", time.Minute)
	if err != nil || !ok {
		t.Fatal("could not take lock")
	}
	e.clk.Advance(15 * time.Second)
	if v, m := mustGet(t, b, "k", pol, lb); v != "v1" || !m.Stale {
		t.Fatalf("%q %+v", v, m)
	}
	waitRefreshes(t, b)
	if lb.calls.Load() != 0 || obs.skips[SkipLocked].Load() != 1 {
		t.Fatalf("calls=%d skipLocked=%d", lb.calls.Load(), obs.skips[SkipLocked].Load())
	}

	// The lock holder refreshes and writes the store.
	if err := e.c.Refresh(context.Background(), "k", pol, l.load); err != nil {
		t.Fatal(err)
	}
	release()

	// Within RefreshRetryInterval b keeps serving its stale copy without
	// another attempt...
	mustGet(t, b, "k", pol, lb)
	waitRefreshes(t, b)
	// ...then re-checks the store and picks the new value up without
	// calling its own loader.
	e.clk.Advance(2 * time.Second)
	if v, m := mustGet(t, b, "k", pol, lb); v != "v1" || !m.Stale {
		t.Fatalf("%q %+v", v, m)
	}
	waitRefreshes(t, b)
	v, m := mustGet(t, b, "k", pol, lb)
	if v != "v2" || m.Stale || m.Source != SourceMemory {
		t.Fatalf("after store recheck: %q %+v", v, m)
	}
	if lb.calls.Load() != 0 || obs.skips[SkipStoreFresher].Load() != 1 {
		t.Fatalf("calls=%d skipStoreFresher=%d", lb.calls.Load(), obs.skips[SkipStoreFresher].Load())
	}
}

func TestExpiredMemoryPrefersNewerStore(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	b, _ := e.replica(t)
	lb := &fakeLoader{}
	mustGet(t, b, "k", pol, lb)
	e.clk.Advance(70 * time.Second)
	if err := e.c.Refresh(context.Background(), "k", pol, l.load); err != nil {
		t.Fatal(err)
	}
	v, m := mustGet(t, b, "k", pol, lb)
	if v != "v2" || m.Source != SourceStore || lb.calls.Load() != 0 {
		t.Fatalf("%q %+v calls=%d", v, m, lb.calls.Load())
	}
}

func TestCorruptStoreEntryIsMiss(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	l := &fakeLoader{}
	for _, raw := range [][]byte{
		{},
		{99, 0, 1, 2, 3},
		append([]byte{envelopeVersion, flagCompressed}, make([]byte, 40)...),
		[]byte("not an envelope at all, but long enough to pass the header length"),
	} {
		e.c.mem.Invalidate("k")
		if err := e.store.Set(ctx, "k", raw, time.Minute); err != nil {
			t.Fatal(err)
		}
		before := l.calls.Load()
		_, m := mustGet(t, e.c, "k", pol, l)
		if m.Source != SourceUpstream || l.calls.Load() != before+1 {
			t.Fatalf("raw %q: %+v; want miss → upstream", raw, m)
		}
	}
	if e.obs.storeErrs.Load() == 0 {
		t.Fatal("decode errors not observed")
	}
}

func TestCallerCancelDoesNotAffectOthers(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	var loaderCtx atomic.Pointer[context.Context]
	load := func(ctx context.Context) (string, error) {
		loaderCtx.Store(&ctx)
		return l.load(ctx)
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() {
		_, _, err := e.c.Get(ctxA, "k", pol, load)
		errA <- err
	}()
	<-l.entered

	type res struct {
		v   string
		err error
	}
	resB := make(chan res, 1)
	go func() {
		v, _, err := e.c.Get(context.Background(), "k", pol, load)
		resB <- res{v, err}
	}()
	time.Sleep(10 * time.Millisecond)

	cancelA()
	select {
	case err := <-errA:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("A err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("A did not return after cancel")
	}
	if err := (*loaderCtx.Load()).Err(); err != nil {
		t.Fatalf("shared load ctx cancelled by A: %v", err)
	}
	close(l.gate)
	select {
	case r := <-resB:
		if r.err != nil || r.v != "v1" {
			t.Fatalf("B: %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("B blocked")
	}
	if l.calls.Load() != 1 {
		t.Fatalf("calls = %d", l.calls.Load())
	}
	// The result was cached even though A gave up.
	if _, m := mustGet(t, e.c, "k", pol, l); m.Source != SourceMemory {
		t.Fatalf("%+v", m)
	}
}

func TestEvictionByWeight(t *testing.T) {
	e := newEnv(t, false, func(o *Options[string]) {
		o.MemoryBytes = 64 << 10 // 64 KiB
		o.Weigh = func(s string) uint32 { return 4 << 10 }
	})
	l := &fakeLoader{}
	for i := range 200 {
		mustGet(t, e.c, fmt.Sprintf("key-%03d", i), pol, l)
	}
	e.c.mem.CleanUp()
	if w := e.c.mem.WeightedSize(); w > 64<<10 {
		t.Fatalf("weighted size %d exceeds capacity", w)
	}
	if n := e.c.mem.EstimatedSize(); n >= 200 || n == 0 {
		t.Fatalf("entries = %d; want eviction to keep it well below 200", n)
	}
}

func TestRefreshForcesLoad(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	if err := e.c.Refresh(context.Background(), "k", pol, l.load); err != nil {
		t.Fatal(err)
	}
	if v, m := mustGet(t, e.c, "k", pol, l); v != "v2" || m.Source != SourceMemory {
		t.Fatalf("%q %+v", v, m)
	}
	boom := errors.New("boom")
	l.setErr(boom)
	if err := e.c.Refresh(context.Background(), "k", pol, l.load); !errors.Is(err, boom) {
		t.Fatalf("Refresh err = %v", err)
	}
	if v, _ := mustGet(t, e.c, "k", pol, l); v != "v2" {
		t.Fatalf("failed Refresh clobbered value: %q", v)
	}
	l.setErr(ErrNotFound)
	if err := e.c.Refresh(context.Background(), "k", pol, l.load); err != nil {
		t.Fatalf("not-found Refresh err = %v", err)
	}
	if _, m := mustGet(t, e.c, "k", pol, l); !m.NotFound {
		t.Fatalf("%+v", m)
	}
}

func TestPeek(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	if _, _, ok := e.c.Peek(ctx, "k"); ok {
		t.Fatal("peek on empty cache")
	}
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	if v, m, ok := e.c.Peek(ctx, "k"); !ok || v != "v1" || m.Stale || m.Source != SourceMemory {
		t.Fatalf("%q %+v %v", v, m, ok)
	}
	b, _ := e.replica(t)
	e.clk.Advance(15 * time.Second)
	if v, m, ok := b.Peek(ctx, "k"); !ok || v != "v1" || !m.Stale || m.Source != SourceStore {
		t.Fatalf("replica peek: %q %+v %v", v, m, ok)
	}
	if _, m, ok := b.Peek(ctx, "k"); !ok || m.Source != SourceMemory {
		t.Fatalf("peek did not promote: %+v", m)
	}
	e.clk.Advance(50 * time.Second) // past Hard
	if _, _, ok := e.c.Peek(ctx, "k"); ok {
		t.Fatal("peek past Hard")
	}
	if l.calls.Load() != 1 {
		t.Fatal("Peek loaded")
	}
}

func TestInvalidate(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	if err := e.c.Invalidate(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.store.Get(context.Background(), "k"); ok {
		t.Fatal("store still has key")
	}
	if v, m := mustGet(t, e.c, "k", pol, l); v != "v2" || m.Source != SourceUpstream {
		t.Fatalf("%q %+v", v, m)
	}
}

func TestStoreTTLAndNamespace(t *testing.T) {
	e := newEnv(t, true, func(o *Options[string]) { o.Namespace = "ns:" })
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	if _, ok, _ := e.store.Get(context.Background(), "ns:k"); !ok {
		t.Fatal("namespaced key missing")
	}
	e.clk.Advance(pol.Hard + pol.StaleIfError - time.Second)
	if _, ok, _ := e.store.Get(context.Background(), "ns:k"); !ok {
		t.Fatal("store entry expired before Hard+StaleIfError")
	}
	e.clk.Advance(2 * time.Second)
	if _, ok, _ := e.store.Get(context.Background(), "ns:k"); ok {
		t.Fatal("store entry outlived Hard+StaleIfError")
	}
}

func TestLoaderPanicIsError(t *testing.T) {
	e := newEnv(t, false)
	_, _, err := e.c.Get(context.Background(), "k", pol, func(context.Context) (string, error) {
		panic("kaboom")
	})
	if err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Fatalf("err = %v", err)
	}
}

func TestInvalidPolicyAndOptions(t *testing.T) {
	e := newEnv(t, false)
	l := &fakeLoader{}
	for _, p := range []Policy{{}, {Soft: -1, Hard: time.Second}, {Hard: time.Second, Negative: -1}} {
		if _, _, err := e.c.Get(context.Background(), "k", p, l.load); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("policy %+v: err = %v", p, err)
		}
	}
	if _, _, err := e.c.Get(context.Background(), "k", pol, nil); err == nil {
		t.Fatal("nil loader accepted")
	}
	// Hard < Soft is clamped up to Soft; Soft-only policies work.
	if v, _ := mustGet(t, e.c, "k2", Policy{Soft: time.Minute}, l); v != "v1" {
		t.Fatal(v)
	}
	if _, err := New(Options[string]{Store: memory.New()}); err == nil {
		t.Fatal("Store without Codec accepted")
	}
	if _, err := New(Options[string]{JitterFraction: 1}); err == nil {
		t.Fatal("JitterFraction 1 accepted")
	}
}

func TestJitter(t *testing.T) {
	c, err := New(Options[string]{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ts := time.Now().UnixNano()
	seen := map[float64]bool{}
	for i := range 1000 {
		j := c.jitterFor(fmt.Sprint("key", i), ts)
		if j < 0 || j >= 0.1 {
			t.Fatalf("jitter %v out of [0, 0.1)", j)
		}
		seen[j] = true
	}
	if len(seen) < 900 {
		t.Fatalf("jitter not spread: %d distinct", len(seen))
	}
	if c.jitterFor("a", 1) != c.jitterFor("a", 1) {
		t.Fatal("jitter not deterministic")
	}
	e := &entry[string]{jitter: 0.1}
	if got := e.eff(100 * time.Second); got != 90*time.Second {
		t.Fatalf("eff = %v", got)
	}
}

func TestBoundedRefreshConcurrency(t *testing.T) {
	e := newEnv(t, false, func(o *Options[string]) { o.MaxConcurrentRefreshes = 2 })
	l := &fakeLoader{}
	for i := range 5 {
		mustGet(t, e.c, fmt.Sprint("k", i), pol, l)
	}
	e.clk.Advance(15 * time.Second)
	l.gate = make(chan struct{})
	for i := range 5 {
		mustGet(t, e.c, fmt.Sprint("k", i), pol, l)
	}
	if s := e.obs.skips[SkipBusy].Load(); s != 3 {
		t.Fatalf("busy skips = %d; want 3", s)
	}
	close(l.gate)
	waitRefreshes(t, e.c)
	if l.calls.Load() != 7 {
		t.Fatalf("calls = %d; want 5 + 2", l.calls.Load())
	}
}

func TestCloseWaitsAndStopsRefreshes(t *testing.T) {
	e := newEnv(t, false)
	l := &fakeLoader{}
	mustGet(t, e.c, "k", pol, l)
	e.clk.Advance(15 * time.Second)
	if err := e.c.Close(); err != nil {
		t.Fatal(err)
	}
	if v, m := mustGet(t, e.c, "k", pol, l); v != "v1" || !m.Stale {
		t.Fatalf("Get after Close: %q %+v", v, m)
	}
	if l.calls.Load() != 1 {
		t.Fatal("background refresh started after Close")
	}
}

func TestGetFresh(t *testing.T) {
	e := newEnv(t, true)
	l := &fakeLoader{}
	if _, _, ok := e.c.GetFresh("k", pol); ok {
		t.Fatal("GetFresh on empty cache reported ok")
	}
	mustGet(t, e.c, "k", pol, l)
	e.clk.Advance(5 * time.Second)
	v, m, ok := e.c.GetFresh("k", pol)
	if !ok || v != "v1" || m.Source != SourceMemory || m.Age != 5*time.Second || m.Stale {
		t.Fatalf("fresh: %q %+v %v", v, m, ok)
	}
	e.clk.Advance(10 * time.Second) // stale: GetFresh must decline without refreshing
	if _, _, ok := e.c.GetFresh("k", pol); ok {
		t.Fatal("GetFresh served a stale entry")
	}
	if n := l.calls.Load(); n != 1 {
		t.Fatalf("GetFresh called the loader: %d calls", n)
	}

	// Negative entries are served while live.
	l2 := &fakeLoader{}
	l2.setErr(ErrNotFound)
	if _, m, err := e.c.Get(context.Background(), "neg", pol, l2.load); err != nil || !m.NotFound {
		t.Fatalf("negative load: %+v %v", m, err)
	}
	if _, m, ok := e.c.GetFresh("neg", pol); !ok || !m.NotFound {
		t.Fatalf("negative GetFresh: %+v %v", m, ok)
	}
	e.clk.Advance(31 * time.Second)
	if _, _, ok := e.c.GetFresh("neg", pol); ok {
		t.Fatal("expired negative entry served")
	}

	// A store-only entry is not visible to GetFresh.
	r, _ := e.replica(t)
	if _, _, ok := r.GetFresh("k", pol); ok {
		t.Fatal("GetFresh read the shared tier")
	}
}
