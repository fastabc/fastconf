package fastconf

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/contracts"
)

type errProvider struct {
	err  error
	fail atomic.Bool
}

func (e *errProvider) Name() string { return "err-provider" }

func (e *errProvider) Describe() contracts.ProviderInfo { return contracts.ProviderInfo{Priority: 0} }

func (e *errProvider) Load(context.Context) (contracts.Snapshot, error) {
	if e.fail.Load() {
		return contracts.Snapshot{}, e.err
	}
	return contracts.Snapshot{Map: map[string]any{"port": 8080}}, nil
}

func TestReload_ProviderFailureSkipsCommit(t *testing.T) {
	boom := errors.New("provider unavailable")
	p := &errProvider{err: boom}
	m, err := New[map[string]any](context.Background(), WithFS(fstest.MapFS{}), WithProvider(p))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	before := m.Snapshot()
	p.fail.Store(true)
	if err := m.Reload(context.Background()); !errors.Is(err, boom) || !errors.Is(err, ErrProvider) {
		t.Fatalf("Reload = %v; want provider cause and ErrProvider", err)
	}
	if m.Snapshot() != before {
		t.Fatal("provider failure replaced committed snapshot")
	}
}

func TestRejectPendingReloads(t *testing.T) {
	m := &Manager[struct{}]{reloadCh: make(chan reloadRequest, 3)}
	first, second := make(chan error, 1), make(chan error, 1)
	m.reloadCh <- reloadRequest{doneCh: first}
	m.reloadCh <- reloadRequest{} // Watch events do not have a waiting caller.
	m.reloadCh <- reloadRequest{doneCh: second}
	m.rejectPendingReloads()
	if len(m.reloadCh) != 0 {
		t.Fatal("pending queue was not drained")
	}
	for _, done := range []chan error{first, second} {
		select {
		case err := <-done:
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("queued error=%v; want ErrClosed", err)
			}
		default:
			t.Fatal("queued caller was not released")
		}
	}
	m.rejectPendingReloads() // Draining an empty queue is safe.
}

func TestRunReloadRequestSkipsCanceledWork(t *testing.T) {
	for _, lifetime := range []bool{false, true} {
		m, err := newManager[struct{}](context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		if lifetime {
			m.lifetimeCancel()
		} else {
			cancel()
		}
		called := false
		done := make(chan error, 1)
		m.runReloadRequest(reloadRequest{ctx: ctx, doneCh: done, run: func(context.Context) error {
			called = true
			return nil
		}})
		cancel()
		m.lifetimeCancel()
		if err := <-done; called || !errors.Is(err, context.Canceled) {
			t.Fatalf("lifetime=%v: called=%v, err=%v; want skipped work and cancellation", lifetime, called, err)
		}
	}
}

// assertNoReloadError fails if Errors holds an entry. Call it after drainWriter,
// which orders every earlier publication before it returns.
func assertNoReloadError[T any](t *testing.T, m *Manager[T]) {
	t.Helper()
	select {
	case re := <-m.Errors():
		t.Fatalf("unexpected Errors entry: reason %q, err %v", re.Reason, re.Err)
	default:
	}
}

// A request whose caller gave up while it was queued never runs. The caller
// gets the context error directly, so Errors must not also carry it.
func TestQueuedCanceledRequestsSkipErrors(t *testing.T) {
	for _, op := range []string{"reload", "plan", "rollback"} {
		t.Run(op, func(t *testing.T) {
			m, target := newRollbackFixture(t)
			before, history := m.Snapshot(), m.History().List()
			release := blockWriter(t, m)

			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				switch op {
				case "reload":
					result <- m.Reload(ctx)
				case "plan":
					_, err := m.Plan(ctx)
					result <- err
				case "rollback":
					result <- m.History().Rollback(ctx, target)
				}
			}()
			select {
			case err := <-result:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("%s with busy writer = %v; want context.DeadlineExceeded", op, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("%s did not return by its deadline", op)
			}

			release()
			drainWriter(t, m)
			assertNoReloadError(t, m)
			if got := m.Snapshot(); got != before {
				t.Fatalf("skipped %s published generation %d; want %d", op, got.Generation(), before.Generation())
			}
			if got := m.History().List(); !slices.Equal(got, history) {
				t.Fatalf("skipped %s changed history", op)
			}
		})
	}
}

// Skipped requests cannot evict a failure already in Errors.
func TestErrorsKeepsFailuresAfterSkippedRequests(t *testing.T) {
	m, _ := newRollbackFixture(t)
	failure := errors.New("real failure")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.submitAndWait(ctx, reloadRequest{
		reason: "real",
		run:    func(context.Context) error { return failure },
	}); !errors.Is(err, failure) {
		t.Fatalf("failing request = %v; want %v", err, failure)
	}
	// Filling the queue only proves no eviction while it can hold more
	// skipped requests than Errors can buffer.
	if cap(m.reloadCh) < cap(m.errorsCh) {
		t.Fatalf("reload queue cap %d < Errors cap %d; the test cannot overflow Errors",
			cap(m.reloadCh), cap(m.errorsCh))
	}
	release := blockWriter(t, m)
	expired, expire := context.WithCancel(context.Background())
	for range cap(m.reloadCh) {
		m.reloadCh <- reloadRequest{ctx: expired, trigger: TriggerManual}
	}
	// Cancel the enqueued requests before allowing the writer to reach them.
	expire()
	release()
	drainWriter(t, m)
	select {
	case re := <-m.Errors():
		if re.Reason != "real" || !errors.Is(re.Err, failure) {
			t.Fatalf("Errors entry = reason %q err %v; want the real failure", re.Reason, re.Err)
		}
	default:
		t.Fatal("real failure missing from Errors")
	}
	assertNoReloadError(t, m)
}
