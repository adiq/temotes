package service

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/maypok86/otter/v2"

	"github.com/adiq/temotes/internal/emote"
	"github.com/adiq/temotes/internal/httpx"
)

// ResponseKey identifies one fully assembled response body. Because it
// contains the content hashes (and statuses) of the constituent sets, an
// entry never goes stale: when a set changes, requests compute a new key
// and the old entry ages out of the bounded cache.
type ResponseKey struct {
	// View names the API version and route shape ("v1", "v2", ...).
	View string
	// Variant is a view-defined canonical encoding of query options
	// (filters); 0 for none.
	Variant uint64
	// Scope is "" for global, else the channel id (prefixed by
	// "<platform>:" for platforms other than Twitch).
	Scope string
	// Extra is view-defined (e.g. a hash of the channel object embedded in
	// the body).
	Extra    uint64
	N        uint8
	Provider [MaxProviders]emote.Provider
	Hash     [MaxProviders]uint64
	Status   [MaxProviders]Status
}

// KeyFor fills a ResponseKey from a Result.
func KeyFor(view string, variant uint64, scope Scope, extra uint64, r *Result) ResponseKey {
	k := ResponseKey{View: view, Variant: variant, Extra: extra, N: uint8(r.n)}
	if scope.isChannel {
		k.Scope = scope.channel.ID
		if p := scope.channel.Platform; p != emote.PlatformTwitch {
			k.Scope = string(p) + ":" + k.Scope
		}
	}
	for i := 0; i < r.n; i++ {
		it := &r.items[i]
		k.Provider[i] = it.Provider
		k.Hash[i] = it.Hash()
		k.Status[i] = it.Status
	}
	return k
}

// Response is an assembled body in every content-coding plus its strong,
// content-derived ETag (quoted).
type Response struct {
	httpx.Variants
	ETag string
}

// ResponseCache is a bounded in-memory cache of assembled responses. It is
// safe for concurrent use.
type ResponseCache struct {
	c           *otter.Cache[ResponseKey, *Response]
	precompress func([]byte) httpx.Variants
}

// NewResponseCache builds a cache bounded to maxBytes (approximately).
// precompress builds the encoded variants (typically
// (*httpx.Compressor).Precompress); nil serves identity only.
func NewResponseCache(maxBytes uint64, precompress func([]byte) httpx.Variants) (*ResponseCache, error) {
	if maxBytes == 0 {
		maxBytes = 48 << 20
	}
	if precompress == nil {
		precompress = func(b []byte) httpx.Variants { return httpx.Variants{Identity: b} }
	}
	c, err := otter.New(&otter.Options[ResponseKey, *Response]{
		MaximumWeight: maxBytes,
		Weigher: func(k ResponseKey, v *Response) uint32 {
			return uint32(min(256+len(k.View)+len(k.Scope)+len(v.ETag)+v.Size(), 1<<32-1))
		},
		// Entries whose sets changed are never read again; let them go
		// even when the cache is not full.
		ExpiryCalculator: otter.ExpiryAccessing[ResponseKey, *Response](time.Hour),
	})
	if err != nil {
		return nil, err
	}
	return &ResponseCache{c: c, precompress: precompress}, nil
}

// Get returns the cached response for k, building it once (concurrent
// misses for the same key share one build) with build otherwise.
func (rc *ResponseCache) Get(ctx context.Context, k ResponseKey, build func() []byte) (*Response, error) {
	if v, ok := rc.c.GetIfPresent(k); ok {
		return v, nil
	}
	v, err := rc.c.Get(context.WithoutCancel(ctx), k, otter.LoaderFunc[ResponseKey, *Response](
		func(context.Context, ResponseKey) (*Response, error) {
			return rc.Assemble(build()), nil
		}))
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, errors.New("service: nil assembled response")
	}
	return v, nil
}

// Assemble precompresses body and derives its ETag without caching it.
func (rc *ResponseCache) Assemble(body []byte) *Response {
	return &Response{Variants: rc.precompress(body), ETag: ETag(body)}
}

// ETag returns a strong, quoted ETag derived from the content (stable
// across processes and replicas).
func ETag(body []byte) string {
	var buf [18]byte
	buf[0] = '"'
	var sum [8]byte
	h := xxhash.Sum64(body)
	for i := range sum {
		sum[i] = byte(h >> (56 - 8*i))
	}
	hex.Encode(buf[1:17], sum[:])
	buf[17] = '"'
	return string(buf[:])
}

// Len is the number of cached responses (tests).
func (rc *ResponseCache) Len() int { return rc.c.EstimatedSize() }

// Close releases the cache's background goroutines.
func (rc *ResponseCache) Close() { rc.c.StopAllGoroutines() }
