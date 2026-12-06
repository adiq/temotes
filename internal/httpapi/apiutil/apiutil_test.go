package apiutil

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/adiq/temotes/internal/config"
)

func marshal(t testing.TB, s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAppendStringMatchesEncodingJSON(t *testing.T) {
	cases := []string{
		"", "Kappa", "<3", "D:", ">(", "&", "a&b<c>d", `"quoted"`, `back\slash`, "\n\r\t\b\f",
		"\x00\x01\x1f\x7f", "żółć", "日本語", "emoji 😀", "\u2028\u2029", "bad\xffutf8", "\xc3", "\xe2\x80",
		":tf:", "cvMask", "R)", ";)", ":-\\", "<script>",
	}
	for _, s := range cases {
		if got, want := string(AppendString(nil, s)), marshal(t, s); got != want {
			t.Errorf("AppendString(%q) = %s; want %s", s, got, want)
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		b := make([]byte, r.IntN(12))
		for i := range b {
			b[i] = byte(r.IntN(256))
		}
		s := string(b)
		if got, want := string(AppendString(nil, s)), marshal(t, s); got != want {
			t.Fatalf("AppendString(%q) = %s; want %s", s, got, want)
		}
	}
}

func FuzzAppendString(f *testing.F) {
	f.Add("<3")
	f.Add("\u2028x\xff")
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := string(AppendString(nil, s)), marshal(t, s); got != want {
			t.Fatalf("AppendString(%q) = %s; want %s", s, got, want)
		}
	})
}

func TestCacheHeaders(t *testing.T) {
	var cfg config.Config
	cfg.Cache.TTLGlobalEmotes = 900 * time.Second
	cfg.Cache.TTLChannelEmotes = 30 * time.Second
	cfg.Cache.TTLTwitchIdentifiers = 7 * 24 * time.Hour
	cfg.Cache.NegativeTTL = 120 * time.Second
	cfg.ProxyMaxAge = 86400 * time.Second
	h := NewCacheHeaders(cfg)
	for got, want := range map[string]string{
		h.Global:   "public, max-age=60, stale-while-revalidate=900",
		h.Channel:  "public, max-age=30, stale-while-revalidate=30",
		h.Identity: "public, max-age=60, stale-while-revalidate=3600",
		h.Degraded: "public, max-age=5",
		h.NotFound: "public, max-age=60",
		h.Proxy:    "public, max-age=86400",
	} {
		if got != want {
			t.Errorf("got %q; want %q", got, want)
		}
	}
	cfg.Cache.NegativeTTL = 0
	if h := NewCacheHeaders(cfg); h.NotFound != NoStore {
		t.Errorf("NotFound without negative caching = %q", h.NotFound)
	}
}
