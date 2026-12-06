// Package provider defines the contract every emote source implements and a
// registry the rest of the service resolves providers through. Adding a
// provider means: implement Provider in a sub-package, register it in
// cmd/temotes, add fixtures under testdata/upstream/<name>.
package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/adiq/temotes/internal/emote"
)

// ErrNotFound means the upstream answered authoritatively that the channel
// has no presence on this provider (no account, no emote set). It is a
// cacheable negative result and is presented to API clients as an empty
// list, never as a failure.
var ErrNotFound = errors.New("provider: not found")

// Provider fetches and normalises emotes from one upstream. Implementations
// must be safe for concurrent use, must honour ctx, must never panic or exit
// on malformed upstream data, and must return emotes in upstream order.
// Implementations do no caching; the cache layer wraps them.
type Provider interface {
	Name() emote.Provider
	// Global returns the provider's global emotes.
	Global(ctx context.Context) ([]emote.Emote, error)
	// Channel returns the emotes active in one channel. It returns
	// ErrNotFound (possibly wrapped) for a channel unknown to the provider
	// and any other error for transient/upstream failures.
	Channel(ctx context.Context, ch emote.ChannelRef) ([]emote.Emote, error)
}

// Registry is an ordered, immutable-after-setup set of providers. Order is
// the canonical order used when a client asks for "all".
type Registry struct {
	order  []emote.Provider
	byName map[emote.Provider]Provider
}

// NewRegistry builds a registry; the argument order is the canonical order.
func NewRegistry(ps ...Provider) (*Registry, error) {
	r := &Registry{byName: make(map[emote.Provider]Provider, len(ps))}
	for _, p := range ps {
		if _, dup := r.byName[p.Name()]; dup {
			return nil, fmt.Errorf("provider %q registered twice", p.Name())
		}
		r.byName[p.Name()] = p
		r.order = append(r.order, p.Name())
	}
	return r, nil
}

// Get returns the provider registered under name.
func (r *Registry) Get(name emote.Provider) (Provider, bool) {
	p, ok := r.byName[name]
	return p, ok
}

// Names returns provider names in canonical order. The slice must not be
// modified.
func (r *Registry) Names() []emote.Provider { return r.order }
