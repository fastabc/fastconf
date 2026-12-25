package source_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/fastabc/fastconf"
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
	return func(ctx context.Context, onCommit func()) error {
		return mgr.Reload(ctx, fastconf.WithReason("push"), fastconf.WithOnCommit(onCommit))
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

func TestPushApplyRequiresOnCommit(t *testing.T) {
	p := source.NewPush("mesh", "json", []byte(`{"port": 8080}`))
	mgr := newPushManager(t, p)
	err := p.Apply(context.Background(), "json", []byte(`{"port": 9000}`), "", func(ctx context.Context, _ func()) error {
		return mgr.Reload(ctx)
	})
	if err == nil || !strings.Contains(err.Error(), "WithOnCommit") {
		t.Fatalf("err = %v, want missing onCommit error", err)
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
