package service

import (
	"time"

	"github.com/adiq/temotes/internal/cache"
)

// Lookup results as understood by obs.Metrics.ObserveCacheLookup.
const (
	lookupMemoryHit = "memory_hit"
	lookupStoreHit  = "store_hit"
	lookupMiss      = "miss"
	lookupStale     = "stale"
	lookupNegative  = "negative"
)

// metricsObserver adapts CacheMetrics to cache.Observer for one named cache.
type metricsObserver struct {
	cache.NopObserver
	m    CacheMetrics
	name string
}

func newObserver(m CacheMetrics, name string) cache.Observer {
	if m == nil {
		return nil
	}
	return metricsObserver{m: m, name: name}
}

func (o metricsObserver) Hit(src cache.Source) {
	if src == cache.SourceStore {
		o.m.ObserveCacheLookup(o.name, lookupStoreHit)
		return
	}
	o.m.ObserveCacheLookup(o.name, lookupMemoryHit)
}

func (o metricsObserver) NegativeHit(cache.Source) { o.m.ObserveCacheLookup(o.name, lookupNegative) }
func (o metricsObserver) Miss()                    { o.m.ObserveCacheLookup(o.name, lookupMiss) }

func (o metricsObserver) StaleServed(bool) { o.m.ObserveCacheLookup(o.name, lookupStale) }

func (o metricsObserver) Load(d time.Duration, outcome cache.LoadOutcome) {
	var err error
	if outcome == cache.LoadError {
		err = errLoad
	}
	o.m.ObserveCacheLoad(o.name, d, err)
}

func (o metricsObserver) RefreshDone(ok bool) {
	var err error
	if !ok {
		err = errLoad
	}
	o.m.ObserveCacheRefresh(o.name, err)
}

type loadError struct{}

func (loadError) Error() string { return "load failed" }

var errLoad error = loadError{}
