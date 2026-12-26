package fastconf

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/obs"
)

// Observer receives the manager's lifecycle events: metrics, audit logs
// and change notifications are all observers. Reload, stage and Committed
// events are delivered synchronously on the reload goroutine, so a slow
// observer delays the next reload; wrap slow observers with observe.Async.
// ProviderError and EventDropped come from provider watcher and notifier
// goroutines, so implementations must be safe for concurrent use. ctx is canceled at
// WithObserverTimeout or on shutdown.
type Observer interface {
	Observe(ctx context.Context, e Event)
}

// StageDependentObserver may be implemented by observers that require every
// unchanged file reload to run all pipeline stages (disabling the input-fingerprint
// no-op shortcut). Passive observers such as metrics, audit logs and event buses
// do not need to implement this interface and preserve the fast path.
type StageDependentObserver interface {
	Observer
	RequireFullPipeline() bool
}

// Event is one of ReloadStarted, ReloadFinished, StageFinished,
// ProviderError, EventDropped or Committed. Switch on the concrete type
// and ignore the rest; new event types may be added.
type Event interface{ event() }

// ReloadStarted is emitted when a reload begins. Trigger is the bounded
// classification of Reason (see ReloadTrigger) and is safe as a metric label.
type ReloadStarted struct {
	Reason  string
	Trigger ReloadTrigger
}

// ReloadFinished is emitted when a reload ends. Err is nil on success,
// including reloads whose result equals the current snapshot.
type ReloadFinished struct {
	Reason  string
	Trigger ReloadTrigger
	Dur     time.Duration
	Err     error
}

// StageFinished reports one pipeline stage: assemble, merge, transform,
// secret, defaults, typed-hooks, decode, field-meta, validate, policy, apply or commit.
// Plan dry-runs report their pipeline stages too, with Trigger TriggerPlan.
type StageFinished struct {
	Stage   string
	Trigger ReloadTrigger
	Dur     time.Duration
	Err     error
}

// ProviderError reports a provider Watch failure, a Watch channel that closes
// before manager shutdown, a resume gap or a managed notifier that stops
// before manager shutdown.
type ProviderError struct {
	Provider string
	Err      error
}

// EventDropped reports a provider change event dropped because the reload
// queue was full.
type EventDropped struct{ Source string }

// Committed is emitted after a new snapshot is published. Diff computes the
// redacted per-path changes from Prev to Next on first call and caches
// them. Diff returns nil if either JSON view cannot be encoded. Layers is
// the number of merged layers.
type Committed struct {
	Prev, Next uint64
	Cause      ReloadCause
	Layers     int
	Diff       func() []DiffEntry
}

func (ReloadStarted) event()  {}
func (ReloadFinished) event() {}
func (StageFinished) event()  {}
func (ProviderError) event()  {}
func (EventDropped) event()   {}
func (Committed) event()      {}

// WithObserver registers observers; events reach them in registration
// order. nil entries fail construction.
func WithObserver(observers ...Observer) Option {
	return func(o *options) {
		for i, ob := range observers {
			if ob == nil {
				o.optionErrs = append(o.optionErrs,
					fmt.Errorf("%w: WithObserver: nil observer at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.observers = append(o.observers, ob)
		}
	}
}

// DefaultObserverTimeout bounds each Observer.Observe call.
const DefaultObserverTimeout = 2 * time.Second

// WithObserverTimeout bounds each Observe call (default
// DefaultObserverTimeout); a negative value disables the deadline. The
// deadline only cancels ctx: an observer that ignores ctx still blocks.
func WithObserverTimeout(d time.Duration) Option {
	return func(o *options) { o.observerTimeout = d }
}

// WithTracer installs a Tracer. Passing nil records a deferred error so
// a missing tracer fails loudly at New() rather than silently dropping
// every span.
func WithTracer(t Tracer) Option {
	return func(o *options) {
		if t == nil {
			o.optionErrs = append(o.optionErrs,
				fmt.Errorf("%w: WithTracer(nil)", fcerr.ErrFastConf))
			return
		}
		o.tracer = t
	}
}

// Tracer starts reload and pipeline spans.
type Tracer = obs.Tracer

// Span records stage attributes, errors and completion.
type Span = obs.Span

// hasObservers reports whether any observer is registered. Call sites check it
// before building an event so a manager without observers never boxes one.
func (m *Manager[T]) hasObservers() bool { return len(m.opts.observers) > 0 }

func (m *Manager[T]) hasStageDependentObserver() bool {
	for _, ob := range m.opts.observers {
		if sd, ok := ob.(StageDependentObserver); ok && sd.RequireFullPipeline() {
			return true
		}
	}
	return false
}

// emitStage and emitReload are the hot-path emitters; they build nothing
// when no observer is registered.
func (m *Manager[T]) emitStage(stage string, trigger ReloadTrigger, d time.Duration, err error) {
	if m.hasObservers() {
		m.emit(StageFinished{Stage: stage, Trigger: trigger, Dur: d, Err: err})
	}
}

func (m *Manager[T]) emitReload(reason string, trigger ReloadTrigger, d time.Duration, err error) {
	if m.hasObservers() {
		m.emit(ReloadFinished{Reason: reason, Trigger: trigger, Dur: d, Err: err})
	}
}

// emit delivers e to every observer on the calling goroutine.
func (m *Manager[T]) emit(e Event) {
	for _, ob := range m.opts.observers {
		m.observe(ob, e)
	}
}

// observe isolates one observer: observers do not take part in publication, so
// a panic is logged and neither reaches the reload nor skips later observers.
func (m *Manager[T]) observe(ob Observer, e Event) {
	ctx, cancel := obs.ObserverContext(m.lifetime, m.opts.observerTimeout)
	defer cancel()
	defer func() {
		if v := recover(); v != nil {
			m.opts.logger.LogAttrs(ctx, slog.LevelError, "fastconf observer panic recovered",
				slog.String("event", fmt.Sprintf("%T", e)), slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
		}
	}()
	ob.Observe(ctx, e)
}

// lazyDiff memoizes the diagnostic diff for Committed.Diff.
func lazyDiff[T any](prev, next *State[T]) func() []DiffEntry {
	var once sync.Once
	var diff []DiffEntry
	return func() []DiffEntry {
		once.Do(func() {
			if prev != nil {
				diff = prev.Diff(next)
			}
		})
		return diff
	}
}

func (m *Manager[T]) startSpan(ctx context.Context, name string) (context.Context, obs.Span) {
	return obs.StartSpan(ctx, m.opts.tracer, name)
}

func setStageAttributes(sp Span, name string, index int, reason string) {
	sp.SetAttribute("fastconf.stage", name)
	sp.SetAttribute("fastconf.stage.index", int64(index))
	sp.SetAttribute("fastconf.reload.reason", reason)
}

// runTimedStage completes the span and stage event even when a stage returns an error.
func (m *Manager[T]) runTimedStage(ctx context.Context, trigger ReloadTrigger, spanName string, fn func(context.Context, Span) error) (time.Duration, error) {
	start := time.Now()
	stage := strings.TrimPrefix(spanName, "fastconf.")
	ctx, sp := m.startSpan(ctx, spanName)
	sp.SetAttribute("fastconf.reload.trigger", string(trigger))
	err := func() (err error) {
		// The innermost timed stage names a panic; an enclosing stage then
		// sees an ordinary error.
		defer recoverPanic(ctx, m.opts.logger, stage, &err)
		return fn(ctx, sp)
	}()
	elapsed := time.Since(start)
	if err != nil {
		sp.RecordError(err)
	}
	sp.SetAttribute("fastconf.stage.elapsed_ms", elapsed.Milliseconds())
	sp.SetAttribute("fastconf.stage.success", err == nil)
	sp.End()
	m.emitStage(stage, trigger, elapsed, err)
	return elapsed, err
}

// Committed snapshot subscriptions.
// SubscribeOption customises a [Subscribe] registration. The only
// constructor today is [WithEqual]; the type is exported so callers can
// write helper functions that return options.
type SubscribeOption[S any] func(*subscribeConfig[S])

// subscribeConfig carries the resolved per-subscriber knobs.
type subscribeConfig[S any] struct {
	equal func(old, new *S) bool
}

// WithEqual replaces reflect.DeepEqual; true suppresses the callback. It is only
// called for two non-nil extracted pointers; nil transitions bypass it. Equal-value
// reloads skip subscribers, including security-metadata-only commits. Use WithObserver
// to observe reloads and metadata commits.
// See docs/cookbook/runtime/subscribe.md for comparator examples.
func WithEqual[S any](equal func(old, new *S) bool) SubscribeOption[S] {
	return func(o *subscribeConfig[S]) { o.equal = equal }
}

// Subscribe calls fn after commits, including rollback, when extract's value changes.
// It compares dereferenced values with reflect.DeepEqual unless WithEqual replaces it;
// nil transitions fire, while two nil values do not. See ExampleSubscribe.
//
// Callbacks run synchronously in registration order on the writer. Return quickly;
// use a bounded worker for I/O. Calling this manager's Reload, Plan, rollback, Close
// or Shutdown synchronously deadlocks. Panics in extract, fn or the comparator are
// recovered and reported on Manager.Errors without affecting other subscribers.
// The returned cancellation function removes the subscription and is safe after Close.
func Subscribe[T any, S any](
	m *Manager[T],
	extract func(*T) *S,
	fn func(old, new *S),
	opts ...SubscribeOption[S],
) (cancel func()) {
	if m == nil || extract == nil || fn == nil {
		return func() {}
	}
	var cfg subscribeConfig[S]
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	equal := cfg.equal
	wrapper := func(prev, next *State[T]) {
		var oldV, newV *S
		if prev != nil && prev.Value() != nil {
			oldV = extract(prev.Value())
		}
		if next != nil && next.Value() != nil {
			newV = extract(next.Value())
		}
		// Both nil — nothing to compare, nothing changed.
		if oldV == nil && newV == nil {
			return
		}
		// Both present — defer to equal (or DeepEqual fallback).
		if oldV != nil && newV != nil {
			if equal != nil {
				if equal(oldV, newV) {
					return
				}
			} else if reflect.DeepEqual(*oldV, *newV) {
				return
			}
		}
		// nil <-> non-nil transitions fall through and fire.
		fn(oldV, newV)
	}
	id := m.subscriberSeq.Add(1)
	m.subscriberMu.Lock()
	m.subscribers[id] = wrapper
	m.subscriberMu.Unlock()
	return func() {
		m.subscriberMu.Lock()
		delete(m.subscribers, id)
		m.subscriberMu.Unlock()
	}
}

// subscriber compares extracted values and invokes one user callback.
type subscriber[T any] func(prev, next *State[T])

// notifySubscribers dispatches every subscriber after a successful commit.
// Each callback runs synchronously inside the reload goroutine, with a
// recover() guard so a misbehaving subscriber never poisons the writer
// or affects other subscribers.
func (m *Manager[T]) notifySubscribers(ctx context.Context, prev, next *State[T]) {
	if next == nil {
		return
	}
	m.subscriberMu.RLock()
	if len(m.subscribers) == 0 {
		m.subscriberMu.RUnlock()
		return
	}
	type keyed struct {
		id uint64
		fn subscriber[T]
	}
	subs := make([]keyed, 0, len(m.subscribers))
	for id, sub := range m.subscribers {
		subs = append(subs, keyed{id, sub})
	}
	m.subscriberMu.RUnlock()
	slices.SortFunc(subs, func(a, b keyed) int { return cmp.Compare(a.id, b.id) })
	for _, s := range subs {
		callSubscriberRecovering(ctx, m, s.fn, prev, next)
	}
}

func callSubscriberRecovering[T any](ctx context.Context, m *Manager[T], fn func(prev, next *State[T]), prev, next *State[T]) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		stack := debug.Stack()
		m.opts.logger.LogAttrs(ctx, slog.LevelError, "subscribe callback panic", slog.Any("panic", r), slog.String("stack", string(stack)))
		// Publication already succeeded; report the panic without rolling it back.
		// Report under the commit's trigger so failures stay attributable.
		m.publishReloadError(next.cause.Trigger, "subscriber-panic", fmt.Errorf("%w in subscriber: %v", ErrPanic, r))
	}()
	fn(prev, next)
}
