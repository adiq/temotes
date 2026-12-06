package apiutil

import (
	"strconv"
	"time"

	"github.com/adiq/temotes/internal/config"
)

// Cache-Control bounds for API JSON.
const (
	// MaxBrowserAge caps max-age so CDNs and browsers pick up refreshed
	// sets within a minute.
	MaxBrowserAge = 60 * time.Second
	// MaxSWR caps stale-while-revalidate.
	MaxSWR = time.Hour
	// DegradedAge is the max-age of a response some provider could not
	// contribute to fresh data, so CDNs do not pin it.
	DegradedAge = 5 * time.Second
	// MaxNotFoundAge caps how long a "user not found" 404 may be cached.
	MaxNotFoundAge = 60 * time.Second
)

// NoStore is the Cache-Control of error responses.
const NoStore = "no-store"

// CacheHeaders are the precomputed Cache-Control values of API responses.
type CacheHeaders struct {
	Global   string // global emote lists
	Channel  string // channel emote lists
	Identity string // channel / user objects
	Degraded string // any list with a degraded or unavailable provider
	NotFound string // 404 for an unknown user (NoStore when negative caching is off)
	Proxy    string // emote image redirects
}

// NewCacheHeaders derives the headers from the configuration.
func NewCacheHeaders(cfg config.Config) CacheHeaders {
	h := CacheHeaders{
		Global:   Fresh(cfg.Cache.TTLGlobalEmotes),
		Channel:  Fresh(cfg.Cache.TTLChannelEmotes),
		Identity: Fresh(cfg.Cache.TTLTwitchIdentifiers),
		Degraded: "public, max-age=" + secs(DegradedAge),
		NotFound: NoStore,
		Proxy:    "public, max-age=" + secs(cfg.ProxyMaxAge),
	}
	if cfg.Cache.NegativeTTL > 0 {
		h.NotFound = "public, max-age=" + secs(max(time.Second, min(cfg.Cache.NegativeTTL, MaxNotFoundAge)))
	}
	return h
}

// Fresh is the Cache-Control for data with the given soft TTL:
// max-age = min(soft, MaxBrowserAge), stale-while-revalidate =
// min(soft, MaxSWR) (never below max-age).
func Fresh(soft time.Duration) string {
	age := max(time.Second, min(soft, MaxBrowserAge))
	swr := max(age, min(soft, MaxSWR))
	return "public, max-age=" + secs(age) + ", stale-while-revalidate=" + secs(swr)
}

func secs(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }
