package render

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/internal/testutil"
)

type cfg struct {
	Name string `yaml:"name"`
	Port int    `yaml:"port"`
}

func TestWire_AtomicWriteAndHook(t *testing.T) {
	dir := t.TempDir()
	templatePath, out := filepath.Join(dir, "template"), filepath.Join(dir, "rendered.conf")
	if err := os.WriteFile(templatePath, []byte("name={{.Name}};port={{.Port}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := fastconf.New[cfg](context.Background(), fastconf.WithFS(fstest.MapFS{"conf.d/base/00.yaml": {Data: []byte("name: app\nport: 8080\n")}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	renderer, err := GoTemplate[cfg](templatePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	cancel, err := Wire(mgr, renderer, out, Options{}, func(_ context.Context, path string) error {
		if path != out {
			t.Errorf("hook path=%q; want %q", path, out)
		}
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	for _, tc := range []struct {
		name     string
		override map[string]any
		want     string
		calls    int
	}{
		{"initial", nil, "name=app;port=8080\n", 1},
		{"reload", map[string]any{"port": 9090}, "name=app;port=9090\n", 2},
		{"unchanged", map[string]any{"port": 9090}, "name=app;port=9090\n", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.override != nil {
				if err := mgr.Reload(context.Background(), fastconf.WithOverride(tc.override)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want || calls != tc.calls {
				t.Fatalf("render=%q hooks=%d; want %q, %d", got, calls, tc.want, tc.calls)
			}
		})
	}
	cancel()
	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"port": 7070})); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("canceled render fired hook: %d", calls)
	}
}

func TestAtomicWrite_CreatesAndReplaces(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "subdir", "result.conf")

	if err := atomicWrite(out, []byte("v1"), 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read v1: %v", err)
	}
	if string(data) != "v1" {
		t.Errorf("v1: got %q want v1", data)
	}

	if err := atomicWrite(out, []byte("v2"), 0o600); err != nil {
		t.Fatalf("second write: %v", err)
	}
	data, err = os.ReadFile(out)
	if err != nil {
		t.Fatalf("read v2: %v", err)
	}
	if string(data) != "v2" {
		t.Errorf("v2: got %q want v2", data)
	}
}

// TestGoTemplate_ParseError verifies that GoTemplate surfaces template
// parse errors at construction time (fail-fast, not at render time).
func TestGoTemplate_ParseError(t *testing.T) {
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "bad.tpl")
	if err := os.WriteFile(tmpl, []byte("{{invalid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := GoTemplate[cfg](tmpl, nil); err == nil {
		t.Error("expected parse error, got nil")
	}
}

// TestGoTemplate_MissingFile verifies that GoTemplate returns an error
// when the template file does not exist.
func TestGoTemplate_MissingFile(t *testing.T) {
	if _, err := GoTemplate[cfg]("/nonexistent/path/tpl.tmpl", nil); err == nil {
		t.Error("expected error for missing template, got nil")
	}
}

func TestWire_OnErrorPreservesLastFile(t *testing.T) {
	for _, stage := range []string{"render", "hook"} {
		t.Run(stage, func(t *testing.T) {
			mgr := newVersionedManager(t)
			out := filepath.Join(t.TempDir(), "out")
			sentinel := errors.New(stage + " failed")
			var reported []error
			hookCalls := 0
			renderer := RendererFunc[versioned](func(v *versioned) ([]byte, error) {
				if stage == "render" && v.V == 2 {
					return nil, sentinel
				}
				return renderV(v)
			})
			cancel, err := Wire(mgr, renderer, out, Options{OnError: func(err error) { reported = append(reported, err) }}, func(context.Context, string) error {
				hookCalls++
				if stage == "hook" && hookCalls > 1 {
					return sentinel
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"v": 2})); err != nil {
				t.Fatal(err)
			}
			if len(reported) != 1 || !errors.Is(reported[0], sentinel) {
				t.Fatalf("reported=%v; want cause %v", reported, sentinel)
			}
			want := "2"
			if stage == "render" {
				want = "1"
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Fatalf("file=%q; want %q", got, want)
			}
		})
	}
}

type versioned struct {
	V     int `json:"v"`
	Other int `json:"other"`
}

func newVersionedManager(t *testing.T) *fastconf.Manager[versioned] {
	t.Helper()
	mfs := fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("v: 1\n")}}
	mgr, err := fastconf.New[versioned](context.Background(), fastconf.WithFS(mfs), fastconf.WithDir("conf.d"))
	if err != nil {
		t.Fatalf("manager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func renderV(v *versioned) ([]byte, error) { return []byte(strconv.Itoa(v.V)), nil }

// A slow initial render must not overwrite a newer reload that finished meanwhile.
func TestWire_InitialRenderDoesNotOverwriteNewerReload(t *testing.T) {
	mgr := newVersionedManager(t)
	out := filepath.Join(t.TempDir(), "out")
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var calls atomic.Int32
	r := RendererFunc[versioned](func(v *versioned) ([]byte, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return renderV(v)
	})
	wired := make(chan func(), 1)
	go func() {
		cancel, err := Wire(mgr, r, out, Options{})
		if err != nil {
			t.Error(err)
		}
		wired <- cancel
	}()
	<-entered
	reloaded := make(chan error, 1)
	go func() { reloaded <- mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"v": 2})) }()
	testutil.WaitFor(t, func() bool { return mgr.Get().V == 2 }, 3*time.Second, "new snapshot committed")
	releaseOnce.Do(func() { close(release) })
	if err := <-reloaded; err != nil {
		t.Fatal(err)
	}
	defer (<-wired)()
	if mgr.Get().V != 2 {
		t.Fatalf("manager V = %d", mgr.Get().V)
	}
	if got, _ := os.ReadFile(out); string(got) != "2" {
		t.Fatalf("file = %q, want 2", got)
	}
}

// Initial write failure must fail Wire synchronously; a subsequent reload write
// failure must not poison the dedupe cache so the next reload retries.
func TestWire_RetriesAfterWriteFailure(t *testing.T) {
	mgr := newVersionedManager(t)
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Wire(mgr, RendererFunc[versioned](renderV), blocked, Options{}); err == nil {
		t.Fatal("Wire succeeded despite initial write failure")
	}

	out := filepath.Join(t.TempDir(), "out")
	var errs atomic.Int32
	cancel, err := Wire(mgr, RendererFunc[versioned](renderV), out, Options{OnError: func(error) { errs.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	// Obstruct destination before a subsequent reload.
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(out, "block"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"v": 2})); err != nil {
		t.Fatal(err)
	}
	if errs.Load() != 1 {
		t.Fatalf("errors = %d, want 1", errs.Load())
	}
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	// Only an unrelated field changes; rendered bytes are still "2" and must retry.
	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"v": 2, "other": 1})); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != "2" {
		t.Fatalf("file = %q, err = %v", got, err)
	}
}

func TestWire_EmptyFirstRenderCreatesFile(t *testing.T) {
	mgr := newVersionedManager(t)
	out := filepath.Join(t.TempDir(), "out")
	cancel, err := Wire(mgr, RendererFunc[versioned](func(*versioned) ([]byte, error) { return nil, nil }), out, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if got, err := os.ReadFile(out); err != nil || len(got) != 0 {
		t.Fatalf("file = %q, err = %v", got, err)
	}
}

func TestHTTPGet_DoesNotFollowRedirect(t *testing.T) {
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	if err := HTTPGet(redirect.URL)(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("hook followed redirect")
	}
	if err := HTTPGet(target.URL)(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := HTTPGet(target.URL)(ctx, ""); err == nil {
		t.Fatal("expected cancellation")
	}
}

func TestWire_InitialRendererPanicPreservesFile(t *testing.T) {
	mgr := newVersionedManager(t)
	out := filepath.Join(t.TempDir(), "out")
	testutil.WriteFile(t, out, "pre-existing content")
	var report error
	cancel, err := Wire(mgr, RendererFunc[versioned](func(*versioned) ([]byte, error) {
		panic("fixture renderer panic")
	}), out, Options{Async: true, OnError: func(err error) {
		report = err
		panic("fixture error reporter panic")
	}})
	if cancel != nil {
		cancel()
		t.Fatal("Wire returned a live worker despite initial renderer failure")
	}
	if !errors.Is(err, fastconf.ErrPanic) || report != err {
		t.Fatalf("Wire error = %v, report = %v; want the same ErrPanic", err, report)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != "pre-existing content" {
		t.Fatalf("file=%q, err=%v; initial renderer failure must leave it alone", got, err)
	}
}

func TestWire_CallbackPanicsDoNotStopLaterGenerations(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run("async="+strconv.FormatBool(async), func(t *testing.T) {
			mgr := newVersionedManager(t)
			out := filepath.Join(t.TempDir(), "out")
			reports := make(chan error, 2)
			updated := make(chan string, 2)
			renderer := RendererFunc[versioned](func(v *versioned) ([]byte, error) {
				if v.V == 2 {
					panic("fixture renderer panic")
				}
				return renderV(v)
			})
			cancel, err := Wire(mgr, renderer, out, Options{
				Async:         async,
				SkipFirstHook: true,
				OnError: func(err error) {
					reports <- err
					panic("fixture error reporter panic")
				},
			}, func(context.Context, string) error {
				if mgr.Get().V == 3 {
					panic("fixture hook panic")
				}
				return nil
			}, func(_ context.Context, path string) error {
				got, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				updated <- string(got)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			reload := func(v int) {
				t.Helper()
				if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"v": v})); err != nil {
					t.Fatalf("reload v=%d: %v", v, err)
				}
			}
			wantPanicReport := func(stage string) {
				t.Helper()
				select {
				case err := <-reports:
					prefix := "render: "
					if stage == "hook" {
						prefix += "hook: "
					}
					if !errors.Is(err, fastconf.ErrPanic) || err.Error() != prefix+fastconf.ErrPanic.Error()+" in "+stage {
						t.Fatalf("report = %v; want sanitized %s panic", err, stage)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("no report for %s panic", stage)
				}
			}
			wantUpdated := func(want string) {
				t.Helper()
				select {
				case got := <-updated:
					if got != want {
						t.Fatalf("next hook read %q; want %q", got, want)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("next hook did not run for %q", want)
				}
			}
			reload(2)
			wantPanicReport("renderer")
			if got, err := os.ReadFile(out); err != nil || string(got) != "1" {
				t.Fatalf("file=%q, err=%v; renderer panic must preserve generation 1", got, err)
			}
			reload(3)
			wantPanicReport("hook")
			wantUpdated("3") // later hook observes the completed write
			reload(4)
			wantUpdated("4") // neither callback panic stops the next generation
			done := make(chan struct{})
			go func() { cancel(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("render worker did not stop")
			}
		})
	}
}

func TestWire_HookDeadlinesArePerInvocation(t *testing.T) {
	mgr := newVersionedManager(t)
	out := filepath.Join(t.TempDir(), "out")
	const timeout = 25 * time.Millisecond
	checked := make(chan error, 2) // initial and async hooks
	var first, second context.Context
	cancel, err := Wire(mgr, RendererFunc[versioned](renderV), out, Options{Async: true, HookTimeout: timeout},
		func(ctx context.Context, _ string) error {
			first = ctx
			<-ctx.Done()
			return nil
		}, nil, func(ctx context.Context, _ string) error {
			second = ctx
			return nil
		}, func(context.Context, string) error {
			firstDeadline, firstOK := first.Deadline()
			secondDeadline, secondOK := second.Deadline()
			if !firstOK || !secondOK || secondDeadline.Sub(firstDeadline) < timeout {
				checked <- errors.New("second hook did not get its own full timeout after the first expired")
			} else if !errors.Is(second.Err(), context.Canceled) {
				checked <- errors.New("second hook context was not canceled on return")
			} else {
				checked <- nil
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	for _, v := range []int{1, 2} {
		if v == 2 {
			if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"v": v})); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case err := <-checked:
			if err != nil {
				t.Errorf("generation %d: %v", v, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("generation %d: hooks did not finish", v)
		}
	}
}

func TestWire_SkipFirstHook_ConcurrentReload(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run("async="+strconv.FormatBool(async), func(t *testing.T) {
			mgr := newVersionedManager(t)
			out := filepath.Join(t.TempDir(), "out")
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			renderer := RendererFunc[versioned](func(v *versioned) ([]byte, error) {
				if v.V == 1 {
					close(entered)
					<-release
				}
				return renderV(v)
			})
			seen := make(chan string, 3)
			wired := make(chan func(), 1)
			go func() {
				cancel, err := Wire(mgr, renderer, out, Options{Async: async, SkipFirstHook: true}, func(_ context.Context, path string) error {
					data, err := os.ReadFile(path)
					if err == nil {
						seen <- string(data)
					}
					return err
				})
				if err != nil {
					t.Error(err)
				}
				wired <- cancel
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("initial render did not start")
			}
			// The writer must finish a concurrent commit even if the first
			// render is blocked. Wire must reconcile this gap after it subscribes.
			reloaded := make(chan error, 1)
			go func() { reloaded <- mgr.Reload(t.Context(), fastconf.WithOverride(map[string]any{"v": 2})) }()
			select {
			case err := <-reloaded:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(time.Second):
				t.Error("initial render blocked the writer")
			}
			unblock()
			select {
			case stop := <-wired:
				if stop == nil {
					t.Fatal("missing cancellation")
				}
				defer stop()
			case <-time.After(2 * time.Second):
				t.Fatal("Wire stalled")
			}
			select {
			case got := <-seen:
				if got != "2" {
					t.Fatalf("first hook observed %q, want 2", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("lost update during first render")
			}
		})
	}
}

func TestWire_AsyncCancel_AbortsInFlightHook(t *testing.T) {
	mgr := newVersionedManager(t)
	started, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	observed := make(chan error, 1)
	var later atomic.Bool
	stop, err := Wire(mgr, RendererFunc[versioned](renderV), filepath.Join(t.TempDir(), "out"),
		Options{Async: true, SkipFirstHook: true, HookTimeout: 10 * time.Second},
		func(ctx context.Context, _ string) error {
			close(started)
			select {
			case <-ctx.Done():
			case <-release:
			}
			observed <- ctx.Err()
			<-release // Cancel must join callbacks; it cannot preempt user code.
			return ctx.Err()
		},
		func(context.Context, string) error { later.Store(true); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(t.Context(), fastconf.WithOverride(map[string]any{"v": 2})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no async hook")
	}
	done := make(chan struct{})
	go func() { stop(); stop(); close(done) }()
	deadline := time.After(200 * time.Millisecond)
	select {
	case err := <-observed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("hook: %v", err)
		}
	case <-deadline:
		t.Fatal("cancel did not interrupt the hook")
	}
	select {
	case <-done:
		t.Fatal("cancel returned while the worker was still in a callback")
	default:
	}
	finish()
	select {
	case <-done:
		if later.Load() {
			t.Fatal("cancellation started a later hook")
		}
	case <-deadline:
		t.Fatal("cancel did not join worker")
	}
}

func TestHTTPGet_SanitizesCredentialsInError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	raw := strings.Replace(srv.URL, "://", "://test-user:test-password@", 1) + "/private-hook?token=test-token"
	for _, tc := range []struct {
		name, url string
		cancel    bool
	}{
		{"status", raw, false}, {"request", raw + "%xx\n", false}, {"transport", raw, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			err := HTTPGet(tc.url)(ctx, "")
			if err == nil {
				t.Fatal("expected error")
			}
			for _, part := range []string{"test-user", "test-password", "private-hook", "test-token"} {
				if strings.Contains(err.Error(), part) {
					t.Error("error exposed URL contents")
				}
			}
			if tc.cancel && !errors.Is(err, context.Canceled) {
				t.Error("missing cancellation cause")
			}
			if tc.name == "status" && !strings.Contains(err.Error(), "500") {
				t.Error("missing response status")
			}
		})
	}
}

func TestHTTPGet_BoundedBodyDrain(t *testing.T) {
	// A response longer than the drain budget need not reach EOF. Hold
	// back the remainder until the hook has returned and closed its body.
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1048576")
		_, _ = w.Write(make([]byte, 64<<10))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := HTTPGet(srv.URL)(ctx, ""); err != nil || ctx.Err() != nil {
		t.Fatalf("hook waited past the drain limit: %v, ctx=%v", err, ctx.Err())
	}
}

func TestHTTPGet_ReusesConnectionAfterSmallBody(t *testing.T) {
	peers := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peers <- r.RemoteAddr
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	hook := HTTPGet(srv.URL)
	for range 2 {
		if err := hook(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
	}
	first, second := <-peers, <-peers
	if first != second {
		t.Fatal("small response did not reuse connection")
	}
}
