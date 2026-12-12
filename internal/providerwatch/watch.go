// Package providerwatch contains FastConf-owned watch and polling helpers.
package providerwatch

import (
	"context"
	"log/slog"
	"maps"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/obs"
)

// Latest retains the most recently decoded streaming document. Callers must
// not mutate a stored map; Snapshot copies its top level and the manager
// deep-clones it before merging. The zero value is a stale, empty snapshot.
type Latest struct {
	mu       sync.RWMutex
	value    map[string]any
	revision string
	loaded   bool
}

// Store accepts a document and retains the last non-empty revision.
func (l *Latest) Store(value map[string]any, revision string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.value, l.loaded = value, true
	if revision != "" {
		l.revision = revision
	}
}

// Snapshot returns the latest document metadata and a shallow map copy.
func (l *Latest) Snapshot() contracts.Snapshot {
	l.mu.RLock()
	defer l.mu.RUnlock()
	value := maps.Clone(l.value)
	if value == nil {
		value = map[string]any{}
	}
	return contracts.Snapshot{Map: value, Revision: l.revision, Stale: !l.loaded}
}

// Offer attempts a nonblocking event send; false reports a full channel.
func Offer(ch chan<- contracts.Event, ev contracts.Event) bool {
	select {
	case ch <- ev:
		return true
	default:
		return false
	}
}

// ColdPublisher creates the nonblocking sender for one polling subscription.
// A poll can read the latest document but cannot replay the requested history.
// Serialize the send with clearing the marker: lease renewal and metadata can
// race to deliver the first event, and a full queue must not consume the gap.
func ColdPublisher(ctx context.Context, out chan<- contracts.Event, from string) func(contracts.Event) bool {
	var mu sync.Mutex
	pendingGap := from != ""
	return func(event contracts.Event) bool {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return false
		}
		event.Gap = event.Gap || pendingGap
		if !Offer(out, event) {
			return false
		}
		pendingGap = false
		return true
	}
}

// Backoff doubles Min up to Max; callers must set 0 < Min <= Max.
// It is owned by one retry loop.
type Backoff struct{ Min, Max, cur time.Duration }

// Next returns Min first, then doubles each delay up to Max.
func (b *Backoff) Next() time.Duration {
	if b.cur == 0 {
		b.cur = b.Min
	}
	d := b.cur
	if b.cur >= b.Max-b.cur {
		b.cur = b.Max
	} else {
		b.cur *= 2
	}
	return d
}

// NextWithJitter returns Next plus uniform jitter in [0, d/2] so concurrent
// workers do not reconnect in lockstep.
func (b *Backoff) NextWithJitter() time.Duration {
	d := b.Next()
	if d <= 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(int64(d/2)+1))
}

// Wait resets the backoff when lived >= healthyWindow (if positive), then
// sleeps for NextWithJitter or returns false if ctx is canceled.
func (b *Backoff) Wait(ctx context.Context, lived, healthyWindow time.Duration) bool {
	if healthyWindow > 0 && lived >= healthyWindow {
		b.Reset()
	}
	t := time.NewTimer(b.NextWithJitter())
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Reset makes the next delay Min again.
func (b *Backoff) Reset() { b.cur = 0 }

// PollReporter passes polling failure transitions to an optional handler: the
// error when polls start failing and nil on the first success after that.
// Errors after ctx is canceled are not polling failures. Handler panics are
// logged without changing the poll result or interrupting polling. Use one value
// per polling goroutine; it is not safe for concurrent use.
type PollReporter struct {
	Handler func(error)
	failing bool
}

// Report records the result of one poll.
func (r *PollReporter) Report(ctx context.Context, err error) {
	if r.Handler == nil || ctx.Err() != nil || (err != nil) == r.failing {
		return
	}
	r.failing = err != nil
	defer func() {
		if recover() != nil {
			obs.GuardLogger(slog.Default()).Error("fastconf/providerwatch: polling error handler panicked")
		}
	}()
	r.Handler(err)
}
