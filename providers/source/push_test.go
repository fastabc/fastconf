package source_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/source"
)

type pushConfig struct {
	Port int    `json:"port"`
	Name string `json:"name"`
}

func newPushManager(t *testing.T, p *source.Push, opts ...fastconf.Option) *fastconf.Manager[pushConfig] {
	t.Helper()
	opts = append([]fastconf.Option{
		fastconf.WithProvider(p),
		fastconf.WithValidator(func(c *pushConfig) error {
			if c.Port <= 0 {
				return fmt.Errorf("port must be positive, got %d", c.Port)
			}
			return nil
		}),
	}, opts...)
	mgr, err := fastconf.New[pushConfig](context.Background(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func applyTo(mgr *fastconf.Manager[pushConfig]) func(context.Context, func()) error {
	return func(ctx context.Context, commitCandidate func()) error {
		return mgr.Reload(ctx, fastconf.WithReason("push"), fastconf.WithAfterReload(commitCandidate))
	}
}

func TestPushApply(t *testing.T) {
	cases := []struct {
		name     string
		data     string
		wantErr  error
		wantPort int
	}{
		{name: "valid document is committed", data: `{"port": 9090}`, wantPort: 9090},
		{name: "validation failure keeps committed", data: `{"port": -1}`, wantErr: fastconf.ErrInvalid, wantPort: 8080},
		{name: "decode failure keeps committed", data: `{"port":`, wantErr: fastconf.ErrProvider, wantPort: 8080},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := source.NewPush("mesh", "application/json", []byte(`{"port": 8080}`))
			mgr := newPushManager(t, p)

			err := p.Apply(context.Background(), "application/json", []byte(tc.data), "r2", applyTo(mgr))
			if tc.wantErr == nil && err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("Apply err = %v, want %v", err, tc.wantErr)
			}
			if got := mgr.Get().Port; got != tc.wantPort {
				t.Fatalf("published port = %d, want %d", got, tc.wantPort)
			}
			// A later reload without a candidate reads the committed document.
			if err := mgr.Reload(context.Background()); err != nil {
				t.Fatalf("Reload: %v", err)
			}
			if got := mgr.Get().Port; got != tc.wantPort {
				t.Fatalf("port after plain reload = %d, want %d", got, tc.wantPort)
			}
		})
	}
}

func TestPushApplyRecordsRevision(t *testing.T) {
	p := source.NewPush("mesh", "json", []byte(`{"port": 8080}`))
	mgr := newPushManager(t, p)
	if err := p.Apply(context.Background(), "json", []byte(`{"port": 8081}`), "rev-7", applyTo(mgr)); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Snapshot().Cause().Revisions["mesh"]; got != "rev-7" {
		t.Fatalf("revision = %q, want rev-7", got)
	}
	// Equal typed values keep the published snapshot, but the source must
	// still acknowledge and retain the new revision.
	before := mgr.Snapshot()
	if err := p.Apply(t.Context(), "json", []byte(`{"port":8081}`), "rev-8", applyTo(mgr)); err != nil {
		t.Fatal(err)
	}
	snap, err := p.Load(t.Context())
	if err != nil || snap.Revision != "rev-8" || mgr.Snapshot() != before {
		t.Fatalf("equal delivery: revision=%q snapshot changed=%v err=%v", snap.Revision, mgr.Snapshot() != before, err)
	}
}

func TestPushApplier(t *testing.T) {
	for _, onEqual := range []bool{false, true} {
		t.Run(fmt.Sprintf("apply on equal=%t", onEqual), func(t *testing.T) {
			p := source.NewPush("mesh", "json", []byte(`{"port":80}`))
			busy := errors.New("port unavailable")
			var calls int
			var reject bool
			opts := []fastconf.Option{
				fastconf.WithApplier(func(_ context.Context, prev, next *pushConfig, meta fastconf.ApplyInfo) error {
					if prev == nil {
						return nil
					}
					calls++
					wantRev := "r2"
					if prev.Port == 81 {
						wantRev = "r3"
					}
					if meta.Generation != 2 || meta.Revisions["mesh"] != wantRev || next.Port != 81 {
						t.Errorf("unexpected candidate: next=%v meta=%+v", next, meta)
					}
					meta.Revisions["mesh"] = "private copy" // must not change the published cause
					if reject {
						return busy
					}
					return nil
				}),
			}
			if onEqual {
				opts = append(opts, fastconf.WithApplyOnEqual())
			}
			m := newPushManager(t, p, opts...)
			apply := func(port int, rev string) error {
				return p.Apply(t.Context(), "json", fmt.Appendf(nil, `{"port":%d}`, port), rev, applyTo(m))
			}
			before := m.Snapshot()
			if err := apply(-1, "invalid"); !errors.Is(err, fastconf.ErrInvalid) || calls != 0 {
				t.Fatalf("validation: calls=%d err=%v", calls, err)
			}
			reject = true
			if err := apply(81, "r2"); !errors.Is(err, busy) || !errors.Is(err, fastconf.ErrApply) {
				t.Fatalf("activation failure: %v", err)
			}
			doc, err := p.Load(t.Context())
			if err != nil || doc.Revision != before.Cause().Revisions["mesh"] || m.Snapshot() != before {
				t.Fatalf("failed delivery changed state: doc=%+v err=%v", doc, err)
			}
			reject = false
			if err := apply(81, "r2"); err != nil || m.Get().Port != 81 || m.Snapshot().Cause().Revisions["mesh"] != "r2" {
				t.Fatalf("retry: %v", err)
			}
			before = m.Snapshot()
			wantCalls := 2
			if onEqual {
				reject = true
				if err := apply(81, "r3"); !errors.Is(err, busy) {
					t.Fatalf("equal activation failure: %v", err)
				}
				if doc, err := p.Load(t.Context()); err != nil || doc.Revision != "r2" {
					t.Fatalf("rejected equal revision: doc=%+v err=%v", doc, err)
				}
				reject = false
				wantCalls += 2
			}
			if err := apply(81, "r3"); err != nil {
				t.Fatal(err)
			}
			doc, err = p.Load(t.Context())
			if err != nil || calls != wantCalls || doc.Revision != "r3" || m.Snapshot() != before {
				t.Fatalf("equal revision: calls=%d doc=%+v snapshot changed=%v err=%v", calls, doc, m.Snapshot() != before, err)
			}
		})
	}
}

func TestPushApplyRejectsOversizedDocument(t *testing.T) {
	p := source.NewPush("mesh", "json", []byte(`{"port": 8080}`)).WithMaxBodyBytes(16)
	called := false
	err := p.Apply(context.Background(), "json", []byte(`{"port": 8080, "name": "too-long"}`), "", func(context.Context, func()) error {
		called = true
		return nil
	})
	if !errors.Is(err, contracts.ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if called {
		t.Fatal("reload ran for an oversized document")
	}
}

func TestPushApplyRequiresAfterReload(t *testing.T) {
	p := source.NewPush("mesh", "json", []byte(`{"port": 8080}`))
	mgr := newPushManager(t, p)
	err := p.Apply(context.Background(), "json", []byte(`{"port": 9000}`), "", func(ctx context.Context, _ func()) error {
		return mgr.Reload(ctx)
	})
	if err == nil || !strings.Contains(err.Error(), "WithAfterReload") {
		t.Fatalf("err = %v, want missing commitCandidate error", err)
	}
	if err := mgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Get().Port; got != 8080 {
		t.Fatalf("uncommitted candidate survived a plain reload: port=%d", got)
	}
}

func TestPushLoadOutsideApplyReturnsCommitted(t *testing.T) {
	p := source.NewPush("mesh", "yaml", []byte("port: 1\n"))
	snap, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Map["port"] != 1 || snap.Revision == "" || !snap.Owned {
		t.Fatalf("snapshot = %+v", snap)
	}
	empty, err := source.NewPush("empty", "", nil).Load(context.Background())
	if err != nil || len(empty.Map) != 0 {
		t.Fatalf("empty snapshot = %+v, err=%v", empty, err)
	}
}

// TestPushApplyConcurrentReloads interleaves Apply with plain reloads, which
// stand in for file and provider events. Every published state must be a
// validated candidate, and a plain reload after a successful Apply must never
// restore an older document.
func TestPushApplyConcurrentReloads(t *testing.T) {
	p := source.NewPush("mesh", "json", []byte(`{"port": 1}`))
	var (
		mu        sync.Mutex
		published []int
	)
	mgr := newPushManager(t, p)
	unsubscribe := fastconf.Subscribe(mgr, func(c *pushConfig) *pushConfig { return c }, func(_, next *pushConfig) {
		mu.Lock()
		published = append(published, next.Port)
		mu.Unlock()
	})
	defer unsubscribe()

	ctx := context.Background()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := mgr.Reload(ctx, fastconf.WithReason("file")); err != nil {
					t.Errorf("plain reload: %v", err)
					return
				}
			}
		})
	}

	last := 1
	for i := 2; i <= 100; i++ {
		port := i
		if i%3 == 0 {
			port = -i // rejected by the validator
		}
		err := p.Apply(ctx, "json", fmt.Appendf(nil, `{"port": %d}`, port), "", applyTo(mgr))
		if port < 0 {
			if !errors.Is(err, fastconf.ErrInvalid) {
				t.Fatalf("Apply(%d) err = %v, want ErrInvalid", port, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("Apply(%d): %v", port, err)
		}
		last = port
		if got := mgr.Get().Port; got != last {
			t.Fatalf("after Apply(%d) published port = %d", port, got)
		}
	}
	close(stop)
	wg.Wait()

	if err := mgr.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Get().Port; got != last {
		t.Fatalf("final port = %d, want %d", got, last)
	}
	mu.Lock()
	defer mu.Unlock()
	prev := 1
	for _, port := range published {
		if port <= 0 {
			t.Fatalf("published rejected candidate %d", port)
		}
		if port < prev {
			t.Fatalf("published %d after %d: a reload restored an older document", port, prev)
		}
		prev = port
	}
}

// A decoder may use its input as scratch space. Its writes must never affect
// either a staged delivery or the last committed document.
type scratchPushDecoder struct{}

func (scratchPushDecoder) Decode(data []byte) (map[string]any, error) {
	port := int(data[0])
	data[0]++
	return map[string]any{"port": port}, nil
}

func TestPushDecoderDoesNotMutateDocument(t *testing.T) {
	const encoding = "fastconf-test-push-scratch"
	codec.Register(encoding, scratchPushDecoder{})
	codec.RegisterExt(encoding, encoding)
	p := source.NewPush("mesh", encoding, []byte{1})
	mgr := newPushManager(t, p)
	if err := mgr.Reload(t.Context()); err != nil || mgr.Get().Port != 1 {
		t.Fatalf("initial document mutated: port=%d err=%v", mgr.Get().Port, err)
	}
	if err := p.Apply(t.Context(), encoding, []byte{2}, "r2", applyTo(mgr)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(t.Context()); err != nil || mgr.Get().Port != 2 {
		t.Fatalf("applied document mutated: port=%d err=%v", mgr.Get().Port, err)
	}
}

func TestPushApplyRequiresCandidateRead(t *testing.T) {
	p := source.NewPush("mesh", "json", []byte(`{"port": 80}`))
	mgr := newPushManager(t, p)
	err := p.Apply(t.Context(), "json", []byte(`{"port": -1}`), "bad", func(_ context.Context, commitCandidate func()) error {
		// Accidentally discard the candidate context: this reload only validates the old value.
		return mgr.Reload(t.Context(), fastconf.WithAfterReload(commitCandidate))
	})
	if err == nil {
		t.Fatal("accepted a delivery the manager never read")
	}
	if err := mgr.Reload(t.Context()); err != nil || mgr.Get().Port != 80 {
		t.Fatalf("last good document not preserved: port=%d err=%v", mgr.Get().Port, err)
	}
}

func TestPushApplyCancelWaitingAdmission(t *testing.T) {
	p := source.NewPush("mesh", "json", []byte(`{"port": 80}`))
	mgr := newPushManager(t, p)
	entered, release, firstDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		firstDone <- p.Apply(t.Context(), "json", []byte(`{"port": 81}`), "", func(ctx context.Context, commit func()) error {
			close(entered)
			<-release
			return applyTo(mgr)(ctx, commit)
		})
	}()
	// Hold the first delivery until the canceled waiter returns.
	defer func() {
		close(release)
		select {
		case err := <-firstDone:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("first delivery did not finish")
		}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first delivery did not enter reload")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- p.Apply(ctx, "json", nil, "", func(context.Context, func()) error { return errors.New("unexpected reload") })
	}()
	cancel()
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting Apply: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled Apply waited for an unrelated reload")
	}
}
