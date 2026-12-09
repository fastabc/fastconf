package fastconf

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/testutil"
)

type resyncProvider struct {
	name  string
	value atomic.Int64
	load  func(context.Context, int64) error
}

func (p *resyncProvider) Name() string { return p.name }
func (p *resyncProvider) Load(ctx context.Context) (contracts.Snapshot, error) {
	v := p.value.Load()
	if p.load != nil {
		if err := p.load(ctx, v); err != nil {
			return contracts.Snapshot{}, err
		}
	}
	return contracts.Snapshot{Map: map[string]any{p.name: v}, Revision: fmt.Sprint(v)}, nil
}

type resyncObserver func(Event)

func (f resyncObserver) Observe(_ context.Context, e Event) { f(e) }

func awaitResync[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for writer/provider barrier")
		var zero T
		return zero
	}
}

// Fill the writer with operations that cannot accidentally publish newer input.
func fillResyncQueue(t *testing.T, m *Manager[map[string]int]) func() {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	m.reloadCh <- reloadRequest{run: func(ctx context.Context) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	awaitResync(t, started)
	for i := 0; i < reloadChanCap; i++ {
		m.reloadCh <- reloadRequest{run: func(context.Context) error { return nil }}
	}
	return unblock
}

func sendResyncEvent(m *Manager[map[string]int], p *resyncProvider) {
	ch := make(chan contracts.Event, 1)
	ch <- contracts.Event{Revision: fmt.Sprint(p.value.Load())}
	close(ch)
	m.consumeProviderEvents(context.Background(), p, ch, "")
}

func TestProviderOverflowConvergesWithoutAnotherEvent(t *testing.T) {
	p := &resyncProvider{name: "value"}
	p.value.Store(1)
	commits := make(chan Committed, 8)
	drops := 0
	m, err := New[map[string]int](context.Background(), WithFS(fstest.MapFS{}), WithProvider(p),
		WithObserver(resyncObserver(func(e Event) {
			if c, ok := e.(Committed); ok {
				commits <- c
			}
			if _, ok := e.(EventDropped); ok {
				drops++
			}
		})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	awaitResync(t, commits)
	release := fillResyncQueue(t, m)
	p.value.Store(2)
	sendResyncEvent(m, p)
	if drops != 1 {
		t.Fatalf("drops=%d", drops)
	}
	release()
	awaitResync(t, commits)
	if got := (*m.Get())["value"]; got != 2 {
		t.Fatalf("last event lost: value=%d", got)
	}
}

func TestProviderOverflowDuringResyncAndMultipleProviders(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	p := &resyncProvider{name: "a", load: func(ctx context.Context, v int64) error {
		if v == 2 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}}
	q := &resyncProvider{name: "b"}
	p.value.Store(1)
	q.value.Store(1)
	m, err := New[map[string]int](context.Background(), WithFS(fstest.MapFS{}), WithProvider(p, q))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	t.Cleanup(unblock)
	releaseWriter := fillResyncQueue(t, m)
	p.value.Store(2)
	sendResyncEvent(m, p)
	releaseWriter()
	awaitResync(t, started)
	p.value.Store(3)
	q.value.Store(10)
	for i := 0; i < 100; i++ {
		sendResyncEvent(m, p)
		sendResyncEvent(m, q)
	}
	if len(m.overflowResyncCh) != 1 {
		t.Fatal("overflow refresh must stay bounded")
	}
	unblock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.submitAndWait(ctx, reloadRequest{run: func(context.Context) error { return nil }}); err != nil {
		t.Fatalf("ordinary request starved: %v", err)
	}
	if got := *m.Get(); got["a"] != 3 || got["b"] != 10 {
		t.Fatalf("did not converge: %v", got)
	}
}

func TestProviderOverflowPauseFailureAndClose(t *testing.T) {
	for _, action := range []string{"pause", "invalid", "close"} {
		t.Run(action, func(t *testing.T) {
			var loads atomic.Int64
			p := &resyncProvider{name: "value", load: func(context.Context, int64) error { loads.Add(1); return nil }}
			p.value.Store(1)
			m, err := New[map[string]int](context.Background(), WithFS(fstest.MapFS{}), WithProvider(p),
				WithValidator(func(c *map[string]int) error {
					if (*c)["value"] < 0 {
						return fmt.Errorf("negative value")
					}
					return nil
				}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close() })
			before := m.Snapshot()
			release := fillResyncQueue(t, m)
			p.value.Store(-1)
			sendResyncEvent(m, p)
			if action == "close" {
				if err := m.Close(); err != nil {
					t.Fatal(err)
				}
				if m.Snapshot() != before {
					t.Fatal("shutdown published pending input")
				}
				return
			}
			if action == "pause" {
				m.Pause()
				m.Resume()
			}
			release()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := m.submitAndWait(ctx, reloadRequest{run: func(context.Context) error { return nil }}); err != nil {
				t.Fatal(err)
			}
			if m.Snapshot() != before {
				t.Fatal("invalid or paused update was published")
			}
			wantLoads := int64(1)
			if action == "invalid" {
				wantLoads = 2
				failure := awaitResync(t, m.Errors())
				if failure.Reason != "provider:resync" {
					t.Fatal(failure)
				}
			}
			if loads.Load() != wantLoads {
				t.Fatalf("loads=%d want=%d", loads.Load(), wantLoads)
			}
			p.value.Store(3)
			if err := m.Reload(ctx); err != nil {
				t.Fatal(err)
			}
			if (*m.Get())["value"] != 3 {
				t.Fatal("explicit recovery failed")
			}
		})
	}
}

// Watcher and notifier failure recovery.
// closingWatcher returns an already-closed channel from every Watch call.
type closingWatcher struct {
	mu    sync.Mutex
	calls []time.Time
}

func (*closingWatcher) Name() string { return "closing" }

func (*closingWatcher) Load(context.Context) (contracts.Snapshot, error) {
	return contracts.Snapshot{Map: map[string]any{"ok": true}}, nil
}

func (w *closingWatcher) Watch(context.Context, string) (<-chan contracts.Event, error) {
	w.mu.Lock()
	w.calls = append(w.calls, time.Now())
	w.mu.Unlock()
	ch := make(chan contracts.Event)
	close(ch)
	return ch, nil
}

func (w *closingWatcher) times() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

type watchClosedCounter struct{ n atomic.Int64 }

func (c *watchClosedCounter) Observe(_ context.Context, e Event) {
	if pe, ok := e.(ProviderError); ok && errors.Is(pe.Err, errWatchClosed) {
		c.n.Add(1)
	}
}

// A Watch that closes its channel immediately must resubscribe with growing
// delays and report each early close. Sleeps never end early, so the lower
// bounds on the gaps are deterministic; jitter only lengthens them.
func TestProviderWatchEarlyCloseBacksOff(t *testing.T) {
	oldMin, oldMax, oldHealthy := providerWatchMinDelay, providerWatchMaxDelay, providerWatchHealthy
	providerWatchMinDelay, providerWatchMaxDelay, providerWatchHealthy = 2*time.Millisecond, 32*time.Millisecond, time.Hour
	t.Cleanup(func() {
		providerWatchMinDelay, providerWatchMaxDelay, providerWatchHealthy = oldMin, oldMax, oldHealthy
	})

	p := &closingWatcher{}
	counter := &watchClosedCounter{}
	m, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.json": &fstest.MapFile{Data: []byte(`{}`)}}),
		WithProvider(p),
		WithObserver(counter),
	)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the timing restore, so it runs first and the watcher
	// goroutine has exited before the variables change back.
	t.Cleanup(func() { _ = m.Close() })

	const n = 7
	testutil.WaitFor(t, func() bool { return len(p.times()) >= n }, 5*time.Second, "provider resubscribes")
	calls := p.times()
	want := providerWatchMinDelay
	for i := 1; i < n; i++ {
		if gap := calls[i].Sub(calls[i-1]); gap < want {
			t.Fatalf("resubscribe #%d after %v; want at least %v", i, gap, want)
		}
		want = min(2*want, providerWatchMaxDelay)
	}
	if got := counter.n.Load(); got < n-1 {
		t.Fatalf("early-close ProviderError events = %d; want at least %d", got, n-1)
	}
}

// failingNotifier returns an error immediately and records each start.
type failingNotifier struct{ closingWatcher }

func (n *failingNotifier) Run(context.Context, func(context.Context) error) error {
	n.mu.Lock()
	n.calls = append(n.calls, time.Now())
	n.mu.Unlock()
	return errors.New("notifier down")
}

// Notifiers restart on the same schedule as provider watches, so shortening
// the shared timing shortens both.
func TestNotifierRestartUsesProviderWatchBackoff(t *testing.T) {
	oldMin, oldMax, oldHealthy := providerWatchMinDelay, providerWatchMaxDelay, providerWatchHealthy
	providerWatchMinDelay, providerWatchMaxDelay, providerWatchHealthy = 2*time.Millisecond, 8*time.Millisecond, time.Hour
	t.Cleanup(func() {
		providerWatchMinDelay, providerWatchMaxDelay, providerWatchHealthy = oldMin, oldMax, oldHealthy
	})
	n := &failingNotifier{}
	m, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.json": &fstest.MapFile{Data: []byte(`{}`)}}),
		WithNotifier(n))
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the timing restore, so it runs first.
	t.Cleanup(func() { _ = m.Close() })

	// With the 250ms production minimum, five restarts take over 7s.
	testutil.WaitFor(t, func() bool { return len(n.times()) >= 6 }, 2*time.Second, "notifier restarts on the shared backoff")
	calls := n.times()
	want := providerWatchMinDelay
	for i := 1; i < 6; i++ {
		if gap := calls[i].Sub(calls[i-1]); gap < want {
			t.Fatalf("restart #%d after %v; want at least %v", i, gap, want)
		}
		want = min(2*want, providerWatchMaxDelay)
	}
}

type sameLabelProvider struct {
	key, rev string
	ch       chan contracts.Event
	started  chan string
	loaded   chan struct{}
	loads    atomic.Int64
}

func (*sameLabelProvider) Name() string { return "same-label" }
func (p *sameLabelProvider) Load(context.Context) (contracts.Snapshot, error) {
	if p.loads.Add(1) == 2 && p.loaded != nil {
		close(p.loaded)
	}
	return contracts.Snapshot{Map: map[string]any{p.key: p.rev}, Revision: p.rev}, nil
}
func (p *sameLabelProvider) Watch(ctx context.Context, from string) (<-chan contracts.Event, error) {
	select {
	case p.started <- from:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if from != "" {
		return nil, nil
	}
	return p.ch, nil
}
func TestSameNameProvidersUseIndependentResumeCursors(t *testing.T) {
	a := &sameLabelProvider{key: "first", rev: "cursor-a", ch: make(chan contracts.Event), started: make(chan string, 4), loaded: make(chan struct{})}
	b := &sameLabelProvider{key: "second", rev: "cursor-b", ch: make(chan contracts.Event), started: make(chan string, 4)}
	m, err := New[map[string]any](t.Context(), WithFS(fstest.MapFS{}), WithProvider(a, b))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	read := func(ch <-chan string) string {
		t.Helper()
		select {
		case got := <-ch:
			return got
		case <-time.After(3 * time.Second):
			t.Fatal("watch did not start")
			return ""
		}
	}
	if read(a.started) != "" || read(b.started) != "" {
		t.Fatal("first watch must not have a cursor")
	}
	select {
	case a.ch <- contracts.Event{Revision: a.rev}:
	case <-time.After(3 * time.Second):
		t.Fatal("first event not received")
	}
	select {
	case <-a.loaded:
	case <-time.After(3 * time.Second):
		t.Fatal("first event did not cause a load")
	}
	select {
	case b.ch <- contracts.Event{Revision: b.rev}:
	case <-time.After(3 * time.Second):
		t.Fatal("second event not received")
	}
	close(b.ch)
	if got := read(b.started); got != b.rev {
		t.Fatalf("second provider resumed from %q, want %q", got, b.rev)
	}
	close(a.ch)
	if got := read(a.started); got != a.rev {
		t.Fatalf("first provider resumed from %q, want %q", got, a.rev)
	}
	s := m.Snapshot()
	if _, exists := s.Cause().Revisions[a.Name()]; exists {
		t.Fatal("ambiguous revision should be omitted")
	}
	if len(s.Sources()) != 2 || s.Sources()[0].Revision != a.rev || s.Sources()[1].Revision != b.rev {
		t.Fatal("per-layer source revisions were lost")
	}
}
