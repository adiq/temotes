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
	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/provider"
	"github.com/adiq/temotes/internal/service"
	"github.com/adiq/temotes/internal/store/memory"
)

const plat emote.Platform = "kick"

// fakeDirectory is a Kick-like provider: one lookup by login returns the
// channel and its emotes.
type fakeDirectory struct {
	mu       sync.Mutex
	docs     map[string]provider.ChannelDocument // by login
	global   []emote.Emote
	err      error
	lookups  atomic.Int32
	channels atomic.Int32
	globals  atomic.Int32
}

func (d *fakeDirectory) Name() emote.Provider     { return "kick" }
func (d *fakeDirectory) Platform() emote.Platform { return plat }

func (d *fakeDirectory) NormalizeLogin(s string) (string, bool) {
	s = strings.ToLower(s)
	if s == "" || len(s) > 40 || strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
		return "", false
	}
	return s, true
}

func (d *fakeDirectory) Lookup(_ context.Context, login string) (provider.ChannelDocument, error) {
	d.lookups.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return provider.ChannelDocument{}, d.err
	}
	doc, ok := d.docs[login]
	if !ok {
		return provider.ChannelDocument{}, fmt.Errorf("kick %q: %w", login, provider.ErrNotFound)
	}
	return doc, nil
}

func (d *fakeDirectory) Global(context.Context) ([]emote.Emote, error) {
	d.globals.Add(1)
	return d.global, nil
}

func (d *fakeDirectory) Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error) {
	d.channels.Add(1)
	if ch.Platform != plat || ch.Login == "" {
		return nil, provider.ErrNotFound
	}
	doc, err := d.Lookup(ctx, ch.Login)
	if err != nil {
		return nil, err
	}
	return doc.Emotes, nil
}

func (d *fakeDirectory) set(fn func(*fakeDirectory)) {
	d.mu.Lock()
	fn(d)
	d.mu.Unlock()
}

type kickFixture struct {
	*fixture
	dir *fakeDirectory
}

// newKickFixture registers aaa, bbb (stable) and the directory
// (experimental). aaa has emotes for Kick user 676 too.
func newKickFixture(t *testing.T, mod func(*service.Options)) *kickFixture {
	t.Helper()
	dir := &fakeDirectory{
		docs: map[string]provider.ChannelDocument{
			"xqc": {ID: "676", Login: "xqc", DisplayName: "xQc", Avatar: "https://a/676", Emotes: mkEmotes("kick", "xqcL", "xqcK")},
		},
		global: mkEmotes("kick", "KickG"),
	}
	f := newFixture(t, func(o *service.Options) {
		a, _ := o.Registry.Get("aaa")
		b, _ := o.Registry.Get("bbb")
		a.(*fakeProvider).channel["676"] = mkEmotes("aaa", "A676")
		reg, err := provider.NewRegistryOf(
			provider.Registration{Provider: a},
			provider.Registration{Provider: b},
			provider.Registration{Provider: dir, Experimental: true},
		)
		if err != nil {
			t.Fatal(err)
		}
		o.Registry = reg
		if mod != nil {
			mod(o)
		}
	})
	return &kickFixture{fixture: f, dir: dir}
}

func TestRegistryExperimental(t *testing.T) {
	f := newKickFixture(t, nil)
	reg := f.svc.Registry()
	if fmt.Sprint(reg.Names()) != "[aaa bbb kick]" || fmt.Sprint(reg.Stable()) != "[aaa bbb]" {
		t.Fatalf("names %v stable %v", reg.Names(), reg.Stable())
	}
	if !reg.Experimental("kick") || reg.Experimental("aaa") || len(reg.Directories()) != 1 {
		t.Fatal("experimental attribute or directories wrong")
	}
	if fmt.Sprint(f.svc.Platforms()) != "[twitch kick]" {
		t.Fatalf("platforms %v", f.svc.Platforms())
	}
	if _, err := provider.NewRegistryOf(provider.Registration{Provider: f.a}, provider.Registration{Provider: f.a, Experimental: true}); err == nil {
		t.Fatal("duplicate registration accepted")
	}
	// Without a directory there is only Twitch.
	if p := newFixture(t, nil).svc.Platforms(); fmt.Sprint(p) != "[twitch]" {
		t.Fatalf("platforms %v", p)
	}
}

// A cold channel + emotes request costs exactly one directory lookup; a
// warm one none. The directory provider's Channel is never called for its
// own platform's channels.
func TestDirectorySingleUpstreamCall(t *testing.T) {
	f := newKickFixture(t, nil)
	ctx := context.Background()
	u, err := f.svc.ResolveOn(ctx, plat, "XQC")
	if err != nil {
		t.Fatal(err)
	}
	want := service.User{Platform: plat, ID: "676", Login: "xqc", DisplayName: "xQc", Avatar: "https://a/676"}
	if u != want {
		t.Fatalf("user %+v", u)
	}
	if ref := u.Ref(); ref != (emote.ChannelRef{Platform: plat, ID: "676", Login: "xqc"}) {
		t.Fatalf("ref %+v", ref)
	}
	provs := []emote.Provider{"kick", "aaa", "bbb"}
	res, err := f.svc.Emotes(ctx, service.ChannelScope(u.Ref()), provs)
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(&res); got != "kick=ok aaa=ok bbb=not_found" {
		t.Fatalf("statuses %s", got)
	}
	if s := res.At(0).Set; s == nil || string(s.Fragment(0)) != "xqcL,xqcK" || s.Provider() != "kick" {
		t.Fatalf("kick set %+v", s)
	}
	if res.At(1).Set.Emotes()[0].Code != "A676" {
		t.Fatal("aaa did not get the Kick user id")
	}
	if n, c := f.dir.lookups.Load(), f.dir.channels.Load(); n != 1 || c != 0 {
		t.Fatalf("cold: %d lookups, %d Channel calls", n, c)
	}
	// Warm: everything from memory, no lookup.
	for range 3 {
		u, err = f.svc.ResolveOn(ctx, plat, "xqc")
		if err != nil {
			t.Fatal(err)
		}
		res, _ = f.svc.Emotes(ctx, service.ChannelScope(u.Ref()), provs)
		if res.At(0).Meta.Source != cache.SourceMemory || statuses(&res) != "kick=ok aaa=ok bbb=not_found" {
			t.Fatalf("warm: %v %s", res.At(0).Meta.Source, statuses(&res))
		}
	}
	if n := f.dir.lookups.Load(); n != 1 {
		t.Fatalf("warm: %d lookups", n)
	}
	// Emotes first (document not cached yet) also costs one lookup, and the
	// resolution after it none.
	f.dir.set(func(d *fakeDirectory) {
		d.docs["other"] = provider.ChannelDocument{ID: "9", Login: "other", Emotes: mkEmotes("kick", "O")}
	})
	res, _ = f.svc.Emotes(ctx, service.ChannelScope(emote.ChannelRef{Platform: plat, ID: "9", Login: "other"}), provs)
	if statuses(&res) != "kick=ok aaa=not_found bbb=not_found" {
		t.Fatal(statuses(&res))
	}
	if _, err := f.svc.ResolveOn(ctx, plat, "other"); err != nil {
		t.Fatal(err)
	}
	if n := f.dir.lookups.Load(); n != 2 {
		t.Fatalf("emotes-first: %d lookups", n)
	}
	// A login that now belongs to someone else is not found for the old id.
	res, _ = f.svc.Emotes(ctx, service.ChannelScope(emote.ChannelRef{Platform: plat, ID: "1", Login: "xqc"}), []emote.Provider{"kick"})
	if statuses(&res) != "kick=not_found" {
		t.Fatal(statuses(&res))
	}
	// Without a login the directory provider's set goes through Channel.
	res, _ = f.svc.Emotes(ctx, service.ChannelScope(emote.ChannelRef{Platform: plat, ID: "676"}), []emote.Provider{"kick"})
	if statuses(&res) != "kick=not_found" || f.dir.channels.Load() != 1 {
		t.Fatalf("%s, %d Channel calls", statuses(&res), f.dir.channels.Load())
	}
	// The directory provider for a Twitch channel: its Channel answers.
	res, _ = f.svc.Emotes(ctx, service.ChannelScope(emote.ChannelRef{ID: "42"}), []emote.Provider{"aaa", "kick"})
	if statuses(&res) != "aaa=ok kick=not_found" {
		t.Fatal(statuses(&res))
	}
}

func TestDirectoryNegativeCaching(t *testing.T) {
	f := newKickFixture(t, nil)
	ctx := context.Background()
	for range 3 {
		if _, err := f.svc.ResolveOn(ctx, plat, "nosuch"); !errors.Is(err, service.ErrUserNotFound) {
			t.Fatalf("unknown: %v", err)
		}
	}
	if n := f.dir.lookups.Load(); n != 1 {
		t.Fatalf("unknown login: %d lookups", n)
	}
	f.clk.Advance(testCache.NegativeTTL + time.Second)
	if _, err := f.svc.ResolveOn(ctx, plat, "nosuch"); !service.IsNotFound(err) {
		t.Fatal(err)
	}
	if n := f.dir.lookups.Load(); n != 2 {
		t.Fatalf("after the negative TTL: %d lookups", n)
	}
	// Invalid logins never reach the directory (nor the cache).
	for _, in := range []string{"", "a b", "a.b", "../x", "ä", strings.Repeat("a", 41), "x/y"} {
		if _, err := f.svc.ResolveOn(ctx, plat, in); !errors.Is(err, service.ErrUserNotFound) {
			t.Fatalf("%q: %v", in, err)
		}
	}
	if n := f.dir.lookups.Load(); n != 2 {
		t.Fatalf("invalid logins: %d lookups", n)
	}
	// Unknown platforms are an error of their own; Twitch is ResolveChannel.
	if _, err := f.svc.ResolveOn(ctx, "youtube", "x"); !errors.Is(err, service.ErrUnknownPlatform) || service.IsNotFound(err) {
		t.Fatalf("youtube: %v", err)
	}
	if u, err := f.svc.ResolveOn(ctx, emote.PlatformTwitch, "adiq"); err != nil || u.ID != "717013" {
		t.Fatalf("twitch: %+v %v", u, err)
	}
	if n := f.dir.lookups.Load(); n != 2 {
		t.Fatalf("twitch reached the directory: %d", n)
	}
}

// Failures: cold is an error (not "not found"), stale data is served
// degraded past the hard TTL, and other providers are unaffected.
func TestDirectoryFailures(t *testing.T) {
	f := newKickFixture(t, nil)
	ctx := context.Background()
	f.dir.set(func(d *fakeDirectory) { d.err = errors.New("kick: 403") })
	if _, err := f.svc.ResolveOn(ctx, plat, "xqc"); err == nil || service.IsNotFound(err) {
		t.Fatalf("cold failure: %v", err)
	}
	f.dir.set(func(d *fakeDirectory) { d.err = nil })
	u, err := f.svc.ResolveOn(ctx, plat, "xqc")
	if err != nil {
		t.Fatal(err)
	}
	f.dir.set(func(d *fakeDirectory) { d.err = errors.New("kick: 403") })
	f.clk.Advance(6*300*time.Second + time.Second)
	if u2, err := f.svc.ResolveOn(ctx, plat, "xqc"); err != nil || u2 != u {
		t.Fatalf("stale resolution: %+v %v", u2, err)
	}
	res, _ := f.svc.Emotes(ctx, service.ChannelScope(u.Ref()), []emote.Provider{"kick", "aaa"})
	if got := statuses(&res); got != "kick=degraded aaa=ok" {
		t.Fatalf("statuses %s", got)
	}
}

func TestDirectorySharedTier(t *testing.T) {
	st := memory.New()
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	f1 := newKickFixture(t, func(o *service.Options) { o.Store = st })
	u1, err := f1.svc.ResolveOn(ctx, plat, "xqc")
	if err != nil {
		t.Fatal(err)
	}
	r1, _ := f1.svc.Emotes(ctx, service.ChannelScope(u1.Ref()), []emote.Provider{"kick"})

	f2 := newKickFixture(t, func(o *service.Options) { o.Store = st })
	u2, err := f2.svc.ResolveOn(ctx, plat, "xqc")
	if err != nil || u2 != u1 {
		t.Fatalf("replica 2: %+v %v", u2, err)
	}
	r2, _ := f2.svc.Emotes(ctx, service.ChannelScope(u2.Ref()), []emote.Provider{"kick"})
	if f2.dir.lookups.Load() != 0 {
		t.Fatal("replica 2 called the directory instead of reading the store")
	}
	if r1.At(0).Hash() != r2.At(0).Hash() || r2.At(0).Hash() == 0 {
		t.Fatal("decoded set differs")
	}
	// Negative entries are shared too.
	_, _ = f1.svc.ResolveOn(ctx, plat, "nosuch")
	if _, err := f2.svc.ResolveOn(ctx, plat, "nosuch"); !service.IsNotFound(err) || f2.dir.lookups.Load() != 0 {
		t.Fatalf("shared negative: %v %d", err, f2.dir.lookups.Load())
	}
}

// Response keys of channels on different platforms with the same id differ.
func TestResponseKeyPlatform(t *testing.T) {
	var r service.Result
	tw := service.KeyFor("v2", 0, service.ChannelScope(emote.ChannelRef{ID: "676"}), 0, &r)
	tw2 := service.KeyFor("v2", 0, service.ChannelScope(emote.ChannelRef{Platform: emote.PlatformTwitch, ID: "676", Login: "x"}), 0, &r)
	k := service.KeyFor("v2", 0, service.ChannelScope(emote.ChannelRef{Platform: plat, ID: "676", Login: "xqc"}), 0, &r)
	if tw != tw2 || tw.Scope != "676" || k.Scope != "kick:676" {
		t.Fatalf("scopes %q %q %q", tw.Scope, tw2.Scope, k.Scope)
	}
}

// Experimental providers are not pre-warmed.
func TestWarmerSkipsExperimental(t *testing.T) {
	f := newKickFixture(t, nil)
	refreshed := make(chan emote.Provider, 16)
	f.svc.StartWarmer(service.WarmOptions{
		After:     func(time.Duration) <-chan time.Time { return make(chan time.Time) },
		OnRefresh: func(p emote.Provider, _ error) { refreshed <- p },
	})
	got := map[emote.Provider]bool{<-refreshed: true, <-refreshed: true}
	f.svc.StopWarmer()
	if !got["aaa"] || !got["bbb"] || len(refreshed) != 0 || f.dir.globals.Load() != 0 {
		t.Fatalf("warmed %v (+%d), kick globals %d", got, len(refreshed), f.dir.globals.Load())
	}
}
