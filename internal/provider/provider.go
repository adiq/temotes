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

// Directory is implemented by a provider whose upstream describes a
// channel of its own platform and that channel's emotes in one document,
// looked up by login (Kick: GET /emotes/{slug}). The service resolves such a
// platform's channels through it and serves the provider's set for the
// channel from the same cached document, so one upstream call answers both.
type Directory interface {
	Provider
	// Platform is the platform whose channels Lookup resolves.
	Platform() emote.Platform
	// NormalizeLogin returns the canonical form of a login, or false when
	// input cannot be a login on the platform (no upstream call is made).
	NormalizeLogin(input string) (string, bool)
	// Lookup fetches one channel by canonical login. It returns ErrNotFound
	// (possibly wrapped) for an unknown channel.
	Lookup(ctx context.Context, login string) (ChannelDocument, error)
}

// ChannelDocument is a channel as a Directory describes it.
type ChannelDocument struct {
	// ID is the stable platform user id (the ChannelRef id).
	ID          string
	Login       string
	DisplayName string
	Avatar      string
	// Emotes are the channel's emotes on the directory's provider, in
	// upstream order.
	Emotes []emote.Emote
}

// Registration is one provider with its registration attributes.
type Registration struct {
	Provider Provider
	// Experimental marks a provider whose upstream is unofficial or
	// unstable (Kick). It is served only when asked for by name (or by an
	// explicit opt-in such as v2's "all-experimental"): it is not part of
	// Stable, so not of "all", and it is not pre-warmed.
	Experimental bool
}

// Registry is an ordered, immutable-after-setup set of providers. Order is
// the canonical order (of "all", and of the provider list).
type Registry struct {
	order        []emote.Provider
	stable       []emote.Provider
	experimental map[emote.Provider]bool
	byName       map[emote.Provider]Provider
}

// NewRegistry builds a registry of stable providers; the argument order is
// the canonical order.
func NewRegistry(ps ...Provider) (*Registry, error) {
	regs := make([]Registration, len(ps))
	for i, p := range ps {
		regs[i] = Registration{Provider: p}
	}
	return NewRegistryOf(regs...)
}

// NewRegistryOf builds a registry from registrations; the argument order is
// the canonical order.
func NewRegistryOf(regs ...Registration) (*Registry, error) {
	r := &Registry{byName: make(map[emote.Provider]Provider, len(regs)), experimental: map[emote.Provider]bool{}}
	for _, reg := range regs {
		p := reg.Provider
		if p == nil {
			return nil, fmt.Errorf("provider: nil provider registered")
		}
		if _, dup := r.byName[p.Name()]; dup {
			return nil, fmt.Errorf("provider %q registered twice", p.Name())
		}
		r.byName[p.Name()] = p
		r.order = append(r.order, p.Name())
		if reg.Experimental {
			r.experimental[p.Name()] = true
		} else {
			r.stable = append(r.stable, p.Name())
		}
	}
	return r, nil
}

// Get returns the provider registered under name.
func (r *Registry) Get(name emote.Provider) (Provider, bool) {
	p, ok := r.byName[name]
	return p, ok
}

// Names returns every provider name in canonical order, experimental ones
// included. The slice must not be modified.
func (r *Registry) Names() []emote.Provider { return r.order }

// Stable returns the names of the providers not registered as experimental,
// in canonical order. The slice must not be modified.
func (r *Registry) Stable() []emote.Provider { return r.stable }

// Experimental reports whether name was registered as experimental.
func (r *Registry) Experimental(name emote.Provider) bool { return r.experimental[name] }

// Directories returns the registered providers that implement Directory, in
// canonical order.
func (r *Registry) Directories() []Directory {
	var out []Directory
	for _, n := range r.order {
		if d, ok := r.byName[n].(Directory); ok {
			out = append(out, d)
		}
	}
	return out
}
