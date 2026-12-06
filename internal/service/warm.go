package service

import (
	"context"
	"sync"
	"time"

	"github.com/adiq/temotes/internal/emote"
)

// WarmOptions configures the global-set pre-warmer.
type WarmOptions struct {
	// Lead is the fraction of the global soft TTL after which a set is
	// refreshed. The cache shortens soft TTLs by up to 10% jitter, so the
	// default 0.8 refreshes before any request can see the set stale.
	Lead float64
	// RetryAfter is the wait after a failed refresh. Default min(soft/10, 30s),
	// at least 1s.
	RetryAfter time.Duration
	// After returns a channel that fires after d (tests inject a fake).
	// Default: a real timer.
	After func(d time.Duration) <-chan time.Time
	// OnRefresh, if set, is called after each refresh attempt (tests).
	OnRefresh func(p emote.Provider, err error)
}

// StartWarmer starts a goroutine that keeps every stable provider's GLOBAL
// set fresh (experimental providers, whose upstreams are unofficial, are
// only called on demand): it refreshes each one immediately, then again shortly before its
// soft TTL (cache.Refresh), so requests for global emotes never wait for an
// upstream. It returns at once; requests arriving before the first refresh
// completes simply load synchronously. A second call is a no-op. Stop it
// with StopWarmer (Close does too).
func (s *Service) StartWarmer(o WarmOptions) {
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	if s.warmStop != nil {
		return
	}
	soft := s.globalPolicy.Soft
	if o.Lead <= 0 || o.Lead >= 1 {
		o.Lead = 0.8
	}
	if o.RetryAfter <= 0 {
		o.RetryAfter = max(time.Second, min(soft/10, 30*time.Second))
	}
	if o.After == nil {
		o.After = time.After
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.warmStop, s.warmDone = cancel, done
	go func() {
		defer close(done)
		s.warmLoop(ctx, o)
	}()
}

// StopWarmer stops the pre-warmer and waits for it to exit (an in-flight
// refresh is cancelled).
func (s *Service) StopWarmer() {
	s.warmMu.Lock()
	stop, done := s.warmStop, s.warmDone
	s.warmMu.Unlock()
	if stop == nil {
		return
	}
	stop()
	<-done
}

func (s *Service) warmLoop(ctx context.Context, o WarmOptions) {
	names := s.reg.Stable()
	if len(names) == 0 {
		return
	}
	next := make([]time.Time, len(names)) // zero: due now
	soft := s.globalPolicy.Soft
	lead := time.Duration(float64(soft) * o.Lead)
	for {
		now := s.clock.Now()
		var wg sync.WaitGroup
		for i, name := range names {
			if now.Before(next[i]) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				next[i] = now.Add(s.warmOne(ctx, name, lead, o))
			}()
		}
		wg.Wait()
		if ctx.Err() != nil {
			return
		}
		earliest := next[0]
		for _, t := range next[1:] {
			if t.Before(earliest) {
				earliest = t
			}
		}
		wait := earliest.Sub(s.clock.Now())
		if wait <= 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-o.After(wait):
		}
	}
}

// warmOne refreshes one provider's global set unless the shared tier
// already holds a recent one (another replica refreshed it), and returns
// how long to wait before the next attempt.
func (s *Service) warmOne(ctx context.Context, name emote.Provider, lead time.Duration, o WarmOptions) time.Duration {
	key := s.globalKeys[name]
	if _, m, ok := s.sets.Peek(ctx, key); ok && !m.NotFound && !m.Stale && m.Age < lead/2 {
		return lead - m.Age
	}
	p, _ := s.reg.Get(name)
	err := s.sets.Refresh(ctx, key, s.globalPolicy, s.loader(p, GlobalScope()))
	if o.OnRefresh != nil {
		o.OnRefresh(name, err)
	}
	if err != nil {
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "pre-warm of global emotes failed", "provider", string(name), "err", err)
		}
		return o.RetryAfter
	}
	return lead
}
