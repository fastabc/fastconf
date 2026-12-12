// Package observe provides composable fastconf.Observer implementations:
// fan-out (Multi), asynchronous delivery (Async), a JSON-lines audit log
// (JSONLines), a metrics-sink adapter (Metrics) and a function adapter
// (Func).
package observe

import (
	"context"
	"encoding/json"
	"io"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fastabc/fastconf"
)

// Func adapts a function to fastconf.Observer.
type Func func(ctx context.Context, e fastconf.Event)

// Observe implements fastconf.Observer.
func (f Func) Observe(ctx context.Context, e fastconf.Event) {
	if f != nil {
		f(ctx, e)
	}
}

type multiObserver []fastconf.Observer

func (m multiObserver) Observe(ctx context.Context, e fastconf.Event) {
	var firstPanic any
	var failed bool
	for _, o := range m {
		if o == nil {
			continue
		}
		if value, panicked := observeChild(ctx, o, e); panicked && !failed {
			firstPanic, failed = value, true
		}
	}
	if failed {
		panic(firstPanic)
	}
}

// Track normal return separately: recover can return nil for panic(nil) with
// legacy panicnil settings. Like any recover, this cannot stop runtime.Goexit.
func observeChild(ctx context.Context, o fastconf.Observer, e fastconf.Event) (value any, panicked bool) {
	defer func() {
		if panicked {
			value = recover()
		}
	}()
	panicked = true
	o.Observe(ctx, e)
	return nil, false
}

func (m multiObserver) RequireFullPipeline() bool {
	for _, o := range m {
		if sd, ok := o.(fastconf.StageDependentObserver); ok && sd.RequireFullPipeline() {
			return true
		}
	}
	return false
}

// Multi delivers every event to each observer in order; nil entries are
// skipped. If children panic, Multi finishes delivery and re-panics with the
// first value so Manager or Async can report it. If any child implements
// fastconf.StageDependentObserver, Multi propagates RequireFullPipeline.
func Multi(observers ...fastconf.Observer) fastconf.Observer {
	return multiObserver(slices.Clone(observers))
}

// AsyncOption customizes Async.
type AsyncOption func(*AsyncObserver)

// WithPanicHandler installs a callback invoked if the wrapped observer panics
// on the async delivery goroutine. A panic in the handler is discarded so
// reporting a failure cannot stop subsequent deliveries.
func WithPanicHandler(fn func(e fastconf.Event, recovered any, stack []byte)) AsyncOption {
	return func(a *AsyncObserver) { a.onPanic = fn }
}

// AsyncObserver delivers events to its target on a dedicated goroutine
// through a bounded queue. Create it with Async and Close it after the
// manager so queued events drain.
type AsyncObserver struct {
	target  fastconf.Observer
	ch      chan fastconf.Event
	done    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	onPanic func(e fastconf.Event, recovered any, stack []byte)
	// mu orders sends against close: Observe holds it shared, Close/Shutdown
	// exclusively, so no send can reach a closed channel.
	mu      sync.RWMutex
	closed  bool
	dropped atomic.Uint64
}

// Async wraps target so Observe never blocks the reload goroutine. When the
// queue (queueCap, minimum 1) is full the event is dropped and counted in
// Dropped. Panics in target are recovered per event so the delivery loop
// continues without crashing the process.
func Async(target fastconf.Observer, queueCap int, opts ...AsyncOption) *AsyncObserver {
	if queueCap < 1 {
		queueCap = 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &AsyncObserver{
		target: target,
		ch:     make(chan fastconf.Event, queueCap),
		done:   make(chan struct{}),
		ctx:    ctx,
		cancel: cancel,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	go a.run()
	return a
}

// RequireFullPipeline propagates StageDependentObserver from the wrapped target.
func (a *AsyncObserver) RequireFullPipeline() bool {
	if a == nil {
		return false
	}
	if sd, ok := a.target.(fastconf.StageDependentObserver); ok {
		return sd.RequireFullPipeline()
	}
	return false
}

func (a *AsyncObserver) run() {
	defer close(a.done)
	defer a.cancel()
	for e := range a.ch {
		a.deliver(e)
	}
}

func (a *AsyncObserver) deliver(e fastconf.Event) {
	defer func() {
		if v := recover(); v != nil && a.onPanic != nil {
			a.reportPanic(e, v, debug.Stack())
		}
	}()
	if a.target != nil {
		a.target.Observe(a.ctx, e)
	}
}

func (a *AsyncObserver) reportPanic(e fastconf.Event, recovered any, stack []byte) {
	defer func() { _ = recover() }()
	a.onPanic(e, recovered, stack)
}

// Observe implements fastconf.Observer.
func (a *AsyncObserver) Observe(_ context.Context, e fastconf.Event) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.closed {
		a.dropped.Add(1)
		return
	}
	select {
	case a.ch <- e:
	default:
		a.dropped.Add(1)
	}
}

// Dropped reports how many events were discarded because the queue was
// full or the observer was closed.
func (a *AsyncObserver) Dropped() uint64 { return a.dropped.Load() }

// Close stops accepting events and waits for queued ones to be delivered.
// Close the manager first; events observed after Close are dropped.
func (a *AsyncObserver) Close() error {
	return a.Shutdown(context.Background())
}

// Shutdown stops accepting events and waits for queued deliveries until ctx
// expires. If ctx ends before delivery completes, the delivery context is
// canceled so cooperative targets can abort promptly.
func (a *AsyncObserver) Shutdown(ctx context.Context) error {
	if a == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		close(a.ch)
	}
	a.mu.Unlock()
	select {
	case <-a.done:
		return nil
	default:
	}
	select {
	case <-a.done:
		return nil
	case <-ctx.Done():
		a.cancel()
		return ctx.Err()
	}
}

// MetricsSink is the method set of the prometheus satellite's Sink
// (observability/metrics/prometheus); Metrics adapts any value with it.
type MetricsSink interface {
	ReloadFinished(trigger string, dur time.Duration, ok bool)
	StageDuration(stage, trigger string, dur time.Duration, ok bool)
	StateGeneration(gen uint64)
	LayersTotal(n int)
	ProviderError(provider string)
	EventDropped(source string)
}

// Metrics translates events into sink calls: reload results and stage
// timings (both tagged with the bounded ReloadTrigger), the committed
// generation and layer count, provider errors and dropped events.
func Metrics(sink MetricsSink) fastconf.Observer {
	if sink == nil {
		return Func(func(context.Context, fastconf.Event) {})
	}
	return Func(func(_ context.Context, e fastconf.Event) {
		switch ev := e.(type) {
		case fastconf.ReloadFinished:
			sink.ReloadFinished(string(ev.Trigger), ev.Dur, ev.Err == nil)
		case fastconf.StageFinished:
			sink.StageDuration(ev.Stage, string(ev.Trigger), ev.Dur, ev.Err == nil)
		case fastconf.Committed:
			sink.StateGeneration(ev.Next)
			sink.LayersTotal(ev.Layers)
		case fastconf.ProviderError:
			sink.ProviderError(ev.Provider)
		case fastconf.EventDropped:
			sink.EventDropped(ev.Source)
		}
	})
}

// JSONLines writes one JSON object per Committed event (reason, trigger,
// commit time, provider revisions, tenant, generations) to w. Writes are
// serialized; w must bound its own blocking. A nil writer returns a no-op observer.
func JSONLines(w io.Writer) fastconf.Observer {
	if w == nil {
		return Func(func(context.Context, fastconf.Event) {})
	}
	var mu sync.Mutex
	enc := json.NewEncoder(w)
	return Func(func(_ context.Context, e fastconf.Event) {
		c, ok := e.(fastconf.Committed)
		if !ok {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(struct {
			Reason     string            `json:"reason"`
			Trigger    string            `json:"trigger,omitempty"`
			At         time.Time         `json:"at"`
			Generation uint64            `json:"generation"`
			Previous   uint64            `json:"previous,omitempty"`
			Revisions  map[string]string `json:"revisions,omitempty"`
			Tenant     string            `json:"tenant,omitempty"`
		}{
			Reason:     c.Cause.Reason,
			Trigger:    string(c.Cause.Trigger),
			At:         c.Cause.At,
			Generation: c.Next,
			Previous:   c.Prev,
			Revisions:  c.Cause.Revisions,
			Tenant:     c.Cause.Tenant,
		})
	})
}
