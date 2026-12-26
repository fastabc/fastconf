package fastconf

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/testutil"
	"github.com/fastabc/fastconf/providers/source"
)

func TestApplierInitial(t *testing.T) {
	rejected := errors.New("listener busy")
	tr := &testutil.RecordingTracer{}
	var finished ReloadFinished
	var commits int
	opts := []Option{
		WithFS(fpFS()), WithTracer(tr),
		WithObserver(observerFunc(func(_ context.Context, event Event) {
			switch e := event.(type) {
			case Committed:
				commits++
			case ReloadFinished:
				finished = e
			}
		})),
		WithApplier(func(_ context.Context, prev, next *snapshotConfig, meta ApplyInfo) error {
			if prev != nil || next.Name != "a" || meta.Trigger != TriggerInitial || meta.Reason != "initial" || meta.Generation != 1 {
				t.Errorf("unexpected initial activation: prev=%v next=%v meta=%+v", prev, next, meta)
			}
			return rejected
		}),
	}
	m, err := New[snapshotConfig](t.Context(), opts...)
	if m != nil || !errors.Is(err, rejected) || !errors.Is(err, ErrApply) || !errors.Is(err, ErrFastConf) {
		t.Fatalf("New: manager=%v err=%v", m, err)
	}
	sp := tr.FindSpan("fastconf.apply")
	if sp == nil || !sp.Ended || !errors.Is(sp.Err, rejected) || !errors.Is(finished.Err, rejected) || commits != 0 {
		t.Fatalf("span=%+v finished=%+v commits=%d", sp, finished, commits)
	}
	// Shared options must be safe to use for one-shot inspection.
	if _, err := Load[snapshotConfig](t.Context(), opts...); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile[snapshotConfig]("conf.d/base/00.yaml", opts...); err != nil {
		t.Fatal(err)
	}
}

func TestApplierInvalidOptions(t *testing.T) {
	owner := WithApplier(func(context.Context, *snapshotConfig, *snapshotConfig, ApplyInfo) error {
		t.Fatal("duplicate activation owners must fail before running either")
		return nil
	})
	if _, err := New[snapshotConfig](t.Context(), WithFS(fpFS()), owner, owner); !errors.Is(err, ErrFastConf) || !strings.Contains(err.Error(), "one activation owner") {
		t.Fatalf("duplicate WithApplier: %v", err)
	}
	for name, opt := range map[string]Option{
		"nil":        WithApplier[snapshotConfig](nil),
		"wrong type": WithApplier(func(context.Context, *int, *int, ApplyInfo) error { return nil }),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New[snapshotConfig](t.Context(), WithFS(fpFS()), opt); !errors.Is(err, ErrFastConf) || !strings.Contains(err.Error(), "WithApplier") {
				t.Fatalf("unexpected option error: %v", err)
			}
		})
	}
}

func TestApplierRejectAndRetry(t *testing.T) {
	fs := fpFS()
	rejected := errors.New("busy")
	var attempts, callbacks, notifications int
	var appliedAt time.Time
	m, err := New[snapshotConfig](t.Context(), WithFS(fs), WithHistory(2),
		WithApplier(func(_ context.Context, prev, next *snapshotConfig, meta ApplyInfo) error {
			if prev == nil {
				return nil
			}
			if prev.Name != "a" || next.Name != "b" || meta.Generation != 2 || meta.Trigger != TriggerManual || meta.Reason != "edit" {
				t.Errorf("unexpected activation: %s -> %s %+v", prev.Name, next.Name, meta)
			}
			attempts++
			switch attempts {
			case 1:
				return rejected
			case 2:
				panic("activation failed")
			}
			appliedAt = time.Now()
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	Subscribe(m, func(c *snapshotConfig) *string { return &c.Name }, func(_, _ *string) { notifications++ })
	before, fingerprint := m.Snapshot(), m.acceptedInputFingerprint
	fs["conf.d/base/00.yaml"].Data = []byte("name: b\n")
	preview, err := m.Plan(t.Context())
	if err != nil || preview.Proposed.Value().Name != "b" || attempts != 0 || fingerprint == ([32]byte{}) {
		t.Fatalf("Plan: result=%v attempts=%d fingerprint=%x err=%v", preview, attempts, fingerprint, err)
	}
	reload := func() error {
		return m.Reload(t.Context(), WithReason("edit"), WithAfterReload(func() { callbacks++ }))
	}
	for _, want := range []error{rejected, ErrPanic} {
		err := reload()
		if !errors.Is(err, want) || !errors.Is(err, ErrApply) || !errors.Is(awaitResync(t, m.Errors()).Err, want) {
			t.Fatalf("reload error = %v, want %v", err, want)
		}
		if m.Snapshot() != before || len(m.History().List()) != 0 || m.acceptedInputFingerprint != fingerprint || notifications != 0 || callbacks != 0 {
			t.Fatal("failed activation changed the snapshot, history, fingerprint or callbacks")
		}
	}
	if err := reload(); err != nil {
		t.Fatal(err)
	}
	after := m.Snapshot()
	if after.Value().Name != "b" || after.Generation() != 2 || after.Cause().At.Before(appliedAt) ||
		!slices.Equal(m.History().List(), []*State[snapshotConfig]{before}) || notifications != 1 || callbacks != 1 {
		t.Fatalf("retry: cause=%+v notifications=%d callbacks=%d", after.Cause(), notifications, callbacks)
	}
}

func TestApplierRollback(t *testing.T) {
	p := &resyncProvider{name: "value"}
	p.value.Store(1)
	rejected := errors.New("rollback unavailable")
	var attempts int
	var finished ReloadFinished
	m, err := New[map[string]int](t.Context(), WithFS(emptyFS()), WithProvider(p), WithHistory(2),
		WithObserver(observerFunc(func(_ context.Context, event Event) {
			if e, ok := event.(ReloadFinished); ok {
				finished = e
			}
		})),
		WithApplier(func(_ context.Context, prev, next *map[string]int, meta ApplyInfo) error {
			if meta.Trigger != TriggerRollback {
				return nil
			}
			if (*prev)["value"] != 2 || (*next)["value"] != 1 || meta.Generation != 3 || meta.Reason != "rollback" || meta.Revisions["value"] != "1" {
				t.Errorf("unexpected rollback: %v -> %v %+v", prev, next, meta)
			}
			meta.Revisions["value"] = "mutated"
			attempts++
			if attempts == 1 {
				return rejected
			}
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	target := m.Snapshot()
	p.value.Store(2)
	if err := m.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	current := m.Snapshot()
	h := m.History()
	if err := h.Rollback(t.Context(), target); !errors.Is(err, rejected) || !errors.Is(err, ErrApply) ||
		finished.Trigger != TriggerRollback || !errors.Is(finished.Err, rejected) {
		t.Fatalf("rollback error=%v finished=%+v", err, finished)
	}
	if m.Snapshot() != current || !slices.Equal(h.List(), []*State[map[string]int]{target}) {
		t.Fatal("rejected rollback changed live state or history")
	}
	if err := h.Rollback(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot(); got.Generation() != 3 || got.Value() != target.Value() || attempts != 2 || target.Cause().Revisions["value"] != "1" {
		t.Fatalf("retry: attempts=%d generation=%d target=%+v", attempts, got.Generation(), target.Cause())
	}
}

func TestApplierWatchFailure(t *testing.T) {
	p := changingWatchProvider{&changingProvider{watch: make(chan contracts.Event, 1)}}
	rejected := errors.New("unavailable")
	m, err := New[map[string]int](t.Context(), WithFS(emptyFS()), WithProvider(p),
		WithApplier(func(_ context.Context, _, _ *map[string]int, meta ApplyInfo) error {
			if meta.Trigger == TriggerProvider {
				return rejected
			}
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before := m.Snapshot()
	p.watch <- contracts.Event{Reason: "tick"}
	if e := awaitResync(t, m.Errors()); e.Trigger != TriggerProvider || !errors.Is(e.Err, rejected) || m.Snapshot() != before {
		t.Fatalf("watch error=%+v snapshot changed=%v", e, m.Snapshot() != before)
	}
}

func TestApplierOnIdenticalFiles(t *testing.T) {
	var generations []uint64
	m, err := New[snapshotConfig](t.Context(), WithFS(fpFS()), WithApplyOnEqual(),
		WithApplier(func(_ context.Context, _, _ *snapshotConfig, meta ApplyInfo) error {
			generations = append(generations, meta.Generation)
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before := m.Snapshot()
	if err := m.Reload(t.Context()); err != nil || !slices.Equal(generations, []uint64{1, 1}) || m.Snapshot() != before {
		t.Fatalf("unchanged files: generations=%v err=%v", generations, err)
	}
}

func TestApplierCancellation(t *testing.T) {
	for _, tc := range []struct {
		name                string
		shutdown, activated bool
	}{
		{name: "caller cancels before activation"},
		{name: "manager closes", shutdown: true},
		{name: "caller cancels after activation", activated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered := make(chan struct{})
			committed := make(chan struct{})
			m, err := New[snapshotConfig](t.Context(), WithFS(fpFS()),
				WithApplier(func(ctx context.Context, prev, next *snapshotConfig, _ ApplyInfo) error {
					if prev == nil {
						return nil
					}
					close(entered)
					select {
					case <-ctx.Done():
						if tc.activated {
							return nil
						}
						return ctx.Err()
					case <-time.After(5 * time.Second):
						return errors.New("applier did not receive cancellation")
					}
				}))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = m.Close() }()
			done := make(chan error, 1)
			go func() {
				done <- m.Reload(ctx, WithOverride(map[string]any{"name": "b"}), WithAfterReload(func() { close(committed) }))
			}()
			// Cancellation must reach the running applier, not just the queue.
			awaitResync(t, entered)
			if tc.shutdown {
				if err := m.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			err = awaitResync(t, done)
			if tc.activated {
				awaitResync(t, committed)
				if m.Get().Name != "b" || (err != nil && !errors.Is(err, context.Canceled)) {
					t.Fatalf("activation lost on cancellation: name=%q err=%v", m.Get().Name, err)
				}
				return
			}
			e := awaitResync(t, m.Errors())
			if !errors.Is(e.Err, context.Canceled) || !errors.Is(e.Err, ErrApply) || m.Get().Name != "a" {
				t.Fatalf("activation not aborted: name=%q err=%v", m.Get().Name, e.Err)
			}
		})
	}
}

type listenerConfig struct {
	Address string `json:"address"`
}

// Exercise a real candidate resource. Preparation failure must not close the
// listener, advance the snapshot or acknowledge the rejected Push revision.
func TestPushApplierWithListener(t *testing.T) {
	const bootstrap = `{"address":"127.0.0.1:0"}`
	p := source.NewPush("policy", "json", []byte(bootstrap))
	var live net.Listener
	defer func() {
		if live != nil {
			_ = live.Close()
		}
	}()
	owner := WithApplier(func(ctx context.Context, _ *listenerConfig, next *listenerConfig, meta ApplyInfo) error {
		if next.Address == "" {
			return errors.New("no authorized starting configuration")
		}
		var lc net.ListenConfig
		candidate, err := lc.Listen(ctx, "tcp4", next.Address)
		if err != nil {
			return err
		}
		if old := live; old != nil {
			_ = old.Close()
		}
		live = candidate
		return nil
	})
	if m, err := New[listenerConfig](t.Context(), WithFS(emptyFS()), WithProvider(source.NewPush("unready", "json", []byte("{}"))), owner); m != nil || !errors.Is(err, ErrApply) || live != nil {
		t.Fatalf("missing bootstrap should not serve: manager=%v listener=%v err=%v", m, live, err)
	}
	m, err := New[listenerConfig](t.Context(), WithFS(emptyFS()), WithProvider(p), owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before := m.Snapshot()
	addr := live.Addr().String()
	err = p.Apply(t.Context(), "json", []byte(`{"address":"`+addr+`"}`), "rejected", func(ctx context.Context, done func()) error {
		return m.Reload(ctx, WithAfterReload(done))
	})
	doc, readErr := p.Load(t.Context())
	if !errors.Is(err, ErrApply) || readErr != nil || doc.Revision != before.Cause().Revisions["policy"] || m.Snapshot() != before {
		t.Fatalf("rejected bind: error=%v read=%v revision=%q generation=%d", err, readErr, doc.Revision, m.Snapshot().Generation())
	}
	conn, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("old listener was not preserved: %v", err)
	}
	_ = conn.Close()
}

// A real Push caller may already have received cancellation while its writer
// later publishes. Read the committed document and effective generation after
// that writer terminates; a failed wait is not a negative acknowledgement.
func TestPushApplierUnknownOutcomeReadback(t *testing.T) {
	p := source.NewPush("policy", "json", []byte(`{"name":"a"}`))
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var serving atomic.Uint64
	m, err := New[snapshotConfig](t.Context(), WithFS(emptyFS()), WithProvider(p),
		WithApplier(func(_ context.Context, prev, _ *snapshotConfig, meta ApplyInfo) error {
			if prev != nil {
				close(started)
				<-release
			}
			serving.Store(meta.Generation)
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	// Unblock the writer even if a failed assertion terminates the test early.
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		returned <- p.Apply(ctx, "json", []byte(`{"name":"b"}`), "r2", func(ctx context.Context, commit func()) error {
			return m.Reload(ctx, WithAfterReload(func() { commit(); close(done) }))
		})
	}()
	awaitResync(t, started)
	cancel()
	if err := awaitResync(t, returned); !errors.Is(err, context.Canceled) || m.Get().Name != "a" {
		t.Fatalf("before writer completed: name=%q err=%v", m.Get().Name, err)
	}
	unblock()
	awaitResync(t, done)
	doc, err := p.Load(t.Context())
	if err != nil || doc.Revision != "r2" || serving.Load() != 2 || m.Snapshot().Generation() != serving.Load() || m.Get().Name != "b" {
		t.Fatalf("eventual activation: serving=%d revision=%q err=%v", serving.Load(), doc.Revision, err)
	}
}
