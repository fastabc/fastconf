package fastconf

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/source"
)

type watchPathTestProvider struct {
	paths []string
}

func (p *watchPathTestProvider) Name() string { return "watch-path-test" }

func (p *watchPathTestProvider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: contracts.PriorityStatic, WatchPaths: p.paths}
}

func (p *watchPathTestProvider) Load(context.Context) (contracts.Snapshot, error) {
	return contracts.Snapshot{Map: map[string]any{}}, nil
}

func TestCollectWatchPaths_IncludesProviderWatchPaths(t *testing.T) {
	root := t.TempDir()
	labels := filepath.Join(root, "podinfo", "labels")
	annotations := filepath.Join(root, "podinfo", "annotations")

	o := &options{dir: root}
	o.addProvider(&watchPathTestProvider{paths: []string{labels, annotations, labels}})
	got := staticWatchPaths(o)

	for _, want := range []string{labels, annotations} {
		abs, err := filepath.Abs(want)
		if err != nil {
			t.Fatal(err)
		}
		if !containsPath(got, abs) {
			t.Fatalf("staticWatchPaths() = %v; missing %q", got, abs)
		}
	}
}

func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}

func TestWatch_PauseResume(t *testing.T) {
	mgr, err := New[snapshotConfig](context.Background(),
		WithFS(emptyFS()), WithProvider(source.NewBytes("a", "yaml", []byte("name: x\n"))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	if mgr.Paused() {
		t.Fatal("default should not be paused")
	}
	mgr.Pause()
	if !mgr.Paused() {
		t.Fatal("expected paused")
	}
	mgr.Resume()
	if mgr.Paused() {
		t.Fatal("expected resumed")
	}
}

type failingWatchProvider struct{ attempted chan struct{} }

func (p failingWatchProvider) Name() string { return "failing" }

func (p failingWatchProvider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: 0}
}

func (p failingWatchProvider) Load(context.Context) (contracts.Snapshot, error) {
	return contracts.Snapshot{Map: map[string]any{"v": 1}}, nil
}

func (p failingWatchProvider) Watch(context.Context, string) (<-chan contracts.Event, error) {
	p.attempted <- struct{}{}
	return nil, errors.New("offline")
}

func TestProviderWatch_CloseStopsRetryLoop(t *testing.T) {
	p := failingWatchProvider{make(chan struct{}, 1)}
	m, err := New[map[string]any](context.Background(), WithFS(fstest.MapFS{}), WithProvider(p))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	select {
	case <-p.attempted:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not start")
	}
	done := make(chan error, 1)
	go func() { done <- m.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("close did not cancel watcher backoff")
	}
}

type panickingWatchProvider struct {
	calls atomic.Int32
	hit   chan struct{}
}

func (p *panickingWatchProvider) Name() string { return "panicking-watcher" }

func (p *panickingWatchProvider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: 0}
}

func (p *panickingWatchProvider) Load(context.Context) (contracts.Snapshot, error) {
	return contracts.Snapshot{Map: map[string]any{"v": 1}}, nil
}

func (p *panickingWatchProvider) Watch(context.Context, string) (<-chan contracts.Event, error) {
	n := p.calls.Add(1)
	if n == 1 {
		panic("boom in watch")
	}
	select {
	case p.hit <- struct{}{}:
	default:
	}
	return nil, nil
}

type watchTestObserver func(Event)

func (f watchTestObserver) Observe(_ context.Context, e Event) { f(e) }

func TestRunProviderWatcherRecoversPanicAndRetries(t *testing.T) {
	oldMin := providerWatchMinDelay
	providerWatchMinDelay = 10 * time.Millisecond
	t.Cleanup(func() { providerWatchMinDelay = oldMin })

	p := &panickingWatchProvider{hit: make(chan struct{}, 1)}
	errCh := make(chan ProviderError, 4)
	obs := watchTestObserver(func(ev Event) {
		if pe, ok := ev.(ProviderError); ok {
			select {
			case errCh <- pe:
			default:
			}
		}
	})
	m, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{}),
		WithProvider(p),
		WithObserver(obs),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	select {
	case pe := <-errCh:
		if !errors.Is(pe.Err, ErrPanic) {
			t.Fatalf("ProviderError.Err = %v; want ErrPanic", pe.Err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for recovered ProviderError")
	}
	select {
	case <-p.hit:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not retry after panic")
	}
}
