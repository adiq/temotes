package cache

import "time"

// Source says which tier answered a Get.
type Source uint8

const (
	SourceNone     Source = iota // nothing was served (error)
	SourceMemory                 // in-process hot tier
	SourceStore                  // shared tier (Redis/Valkey or memory store)
	SourceUpstream               // the loader, during this call
)

func (s Source) String() string {
	switch s {
	case SourceMemory:
		return "memory"
	case SourceStore:
		return "store"
	case SourceUpstream:
		return "upstream"
	default:
		return "none"
	}
}

// LoadOutcome classifies one loader invocation.
type LoadOutcome uint8

const (
	LoadOK LoadOutcome = iota
	LoadNotFound
	LoadError
)

func (o LoadOutcome) String() string {
	switch o {
	case LoadOK:
		return "ok"
	case LoadNotFound:
		return "not_found"
	default:
		return "error"
	}
}

// SkipReason says why a background refresh did not call the loader.
type SkipReason uint8

const (
	SkipBusy         SkipReason = iota // MaxConcurrentRefreshes reached
	SkipLocked                         // another replica holds the refresh lock
	SkipCooldown                       // key is in its post-failure cooldown
	SkipStoreFresher                   // the shared tier already had a fresh value; it was promoted
)

func (r SkipReason) String() string {
	switch r {
	case SkipBusy:
		return "busy"
	case SkipLocked:
		return "locked"
	case SkipCooldown:
		return "cooldown"
	default:
		return "store_fresher"
	}
}

// Observer receives cache events for metrics. Methods are called on the
// request path and must be cheap and non-blocking. Embed NopObserver to
// implement only some of them. A nil Options.Observer is valid.
type Observer interface {
	// Hit: a positive value (fresh or stale) was served from memory or store.
	Hit(src Source)
	// NegativeHit: a remembered "not found" was served from memory or store.
	NegativeHit(src Source)
	// Miss: no tier had a usable entry; the call went to the loader (or
	// was answered from the failure cooldown).
	Miss()
	// StaleServed: a value past Soft was served. upstreamFailed is true when
	// it was served because the loader failed (stale-if-error).
	StaleServed(upstreamFailed bool)
	// Load: one loader invocation finished (synchronous, background or
	// Refresh). d is wall-clock time.
	Load(d time.Duration, outcome LoadOutcome)
	// RefreshDone: a background refresh that called the loader finished.
	RefreshDone(ok bool)
	// RefreshSkipped: a background refresh was due but did not load.
	RefreshSkipped(reason SkipReason)
	// StoreError: a shared-tier operation failed (op is "get", "set",
	// "delete", "lock", "decode" or "encode"). The request continued.
	StoreError(op string, err error)
}

// NopObserver implements Observer with no-ops.
type NopObserver struct{}

func (NopObserver) Hit(Source)                      {}
func (NopObserver) NegativeHit(Source)              {}
func (NopObserver) Miss()                           {}
func (NopObserver) StaleServed(bool)                {}
func (NopObserver) Load(time.Duration, LoadOutcome) {}
func (NopObserver) RefreshDone(bool)                {}
func (NopObserver) RefreshSkipped(SkipReason)       {}
func (NopObserver) StoreError(string, error)        {}

var _ Observer = NopObserver{}
