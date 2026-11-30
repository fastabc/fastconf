// Package coalesce combines bursts independently per key, bounded by MaxLag.
// Swap commits shorten the window for Kubernetes ..data swaps. It depends only on
// the standard library; the repository dependency check enforces this boundary.
package coalesce

import (
	"strings"
	"sync"
	"time"
)

// Defaults for Options. Exported so the root package (options.go) can
// re-export the canonical values without duplicating the numbers.
const (
	DefaultQuiet    = 30 * time.Millisecond
	DefaultMaxLag   = 250 * time.Millisecond
	DefaultSwapHint = 5 * time.Millisecond
)

// Options configures a Coalescer. Zero values fall back to the
// Default* constants in this package.
type Options struct {
	// Quiet is the silent-window after which a burst with no further
	// events fires. Default: DefaultQuiet.
	Quiet time.Duration
	// MaxLag is the hard upper bound on a burst's lifetime. Once
	// exceeded the burst is force-flushed even if new events keep
	// arriving. Default: DefaultMaxLag.
	MaxLag time.Duration
	// SwapHint is the (much shorter) quiet window applied once a
	// caller-provided swap-commit event is observed. Default:
	// DefaultSwapHint. Clamped to <= Quiet.
	SwapHint time.Duration
}

func (o Options) normalize() Options {
	if o.Quiet <= 0 {
		o.Quiet = DefaultQuiet
	}
	if o.MaxLag <= 0 {
		o.MaxLag = DefaultMaxLag
	}
	if o.SwapHint <= 0 {
		o.SwapHint = DefaultSwapHint
	}
	// SwapHint must not exceed Quiet — that would invert the contract
	// (a swap should fire sooner than a normal event burst, never later).
	if o.SwapHint > o.Quiet {
		o.SwapHint = o.Quiet
	}
	return o
}

// Coalescer is safe for concurrent Push calls; each key gets its own
// independent burst with its own timer.
type Coalescer struct {
	opts Options
	fn   func(key, reason string)

	mu        sync.Mutex
	bursts    map[string]*burst
	stopped   bool
	callbacks sync.WaitGroup
}

type burst struct {
	timer    *time.Timer
	deadline time.Time
	fireAt   time.Time
	reasons  []string
	swapSeen bool
}

// New creates a coalescer; fn runs in background goroutines and should return promptly.
func New(opts Options, fn func(key, reason string)) *Coalescer {
	return &Coalescer{
		opts:   opts.normalize(),
		fn:     fn,
		bursts: map[string]*burst{},
	}
}

// Push records an event and rearms its key's window. swapCommit shortens it to
// SwapHint; later non-swap events cannot extend it. Push is concurrent-safe and
// never waits for fn.
func (c *Coalescer) Push(key, reason string, swapCommit bool) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}

	now := time.Now()
	var (
		evictedReasons []string
		fireEvicted    bool
	)

	b, ok := c.bursts[key]
	if ok && !now.Before(b.deadline) {
		// MaxLag exceeded: flush the existing burst now and start fresh
		// with this event as the seed for a new burst.
		if b.timer != nil {
			b.timer.Stop()
		}
		evictedReasons = b.reasons
		fireEvicted = len(evictedReasons) > 0
		delete(c.bursts, key)
		ok = false
	}

	if !ok {
		b = &burst{deadline: now.Add(c.opts.MaxLag)}
		c.bursts[key] = b
	}
	b.reasons = append(b.reasons, reason)
	if !b.swapSeen || swapCommit {
		window := c.opts.Quiet
		if swapCommit {
			b.swapSeen = true
			window = c.opts.SwapHint
		}
		b.fireAt = now.Add(min(window, b.deadline.Sub(now)))
		delay := time.Until(b.fireAt)
		if b.timer == nil {
			b.timer = time.AfterFunc(delay, func() { c.flush(key, b) })
		} else {
			b.timer.Reset(delay)
		}
	}

	if fireEvicted {
		c.callbacks.Go(func() { c.fn(key, joinUnique(evictedReasons)) })
	}
	c.mu.Unlock()
}

// flush is the timer callback; it acquires the lock, removes the burst,
// and dispatches fn with the collected reasons.
func (c *Coalescer) flush(key string, self *burst) {
	c.mu.Lock()
	b, ok := c.bursts[key]
	// Reset can schedule a new callback while the previous one waits for mu.
	// The later timer owns the dispatch if its quiet window is still open.
	if !ok || b != self || c.stopped {
		c.mu.Unlock()
		return
	}
	if rem := time.Until(b.fireAt); rem > 0 {
		// Timer fired early or was extended by Push; reschedule so the burst
		// is never silently stranded.
		b.timer.Reset(rem)
		c.mu.Unlock()
		return
	}
	delete(c.bursts, key)
	reasons := b.reasons
	c.callbacks.Add(1)
	c.mu.Unlock()
	defer c.callbacks.Done()

	if len(reasons) == 0 {
		return
	}
	c.fn(key, joinUnique(reasons))
}

// Stop disarms every pending burst and drops their reasons. Subsequent
// Push calls are no-ops. Stop waits for dispatched callbacks and is idempotent.
// Callbacks must not call Stop synchronously.
func (c *Coalescer) Stop() {
	c.mu.Lock()
	c.stopped = true
	for k, b := range c.bursts {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(c.bursts, k)
	}
	c.mu.Unlock()
	c.callbacks.Wait()
}

// joinUnique returns the input reasons joined by ',' with duplicates
// collapsed. Order is preserved (first-seen wins) so the joined string
// remains a useful audit/log breadcrumb.
func joinUnique(in []string) string {
	if len(in) <= 1 {
		return strings.Join(in, ",")
	}
	seen := make(map[string]struct{}, len(in))
	out := in[:0]
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}
