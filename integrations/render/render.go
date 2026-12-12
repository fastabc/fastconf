// Package render writes configuration for file-based daemons. Wire subscribes
// to snapshots, renders into a temporary file, atomically renames it, then runs
// change hooks. Rendering or write failures preserve the previous destination.
package render

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/internal/obs"
	"github.com/fastabc/fastconf/internal/providerhttp"
	"github.com/fastabc/fastconf/providers/support"
)

// Renderer converts a typed configuration snapshot to file contents.
type Renderer[T any] interface {
	Render(value *T) ([]byte, error)
}

// RendererFunc adapts a free function to the Renderer interface.
type RendererFunc[T any] func(*T) ([]byte, error)

// Render implements Renderer.
func (f RendererFunc[T]) Render(v *T) ([]byte, error) { return f(v) }

// Hook runs after a successful atomic write. A failure is reported through
// Options.OnError and does not roll back the write or skip later hooks.
type Hook func(ctx context.Context, outPath string) error

// Options configures Wire. The zero value is valid: temp files are
// created next to the destination, hooks have a 5s deadline and the file
// mode defaults to 0o644.
type Options struct {
	// FileMode for the rendered file (default 0o644).
	FileMode os.FileMode
	// HookTimeout sets a separate context deadline for each hook (default 5s).
	// Hooks must observe their context to stop when the deadline expires.
	HookTimeout time.Duration
	// OnError, when non-nil, receives every render/write/hook failure.
	// Renderer and hook panics are reported as ErrPanic without the panic value.
	// When nil, failures are silently ignored. If OnError itself panics, a
	// best-effort diagnostic is logged without interrupting rendering.
	OnError func(err error)
	// SkipFirstHook, when true, writes the file once on Wire() but does
	// NOT fire hooks for that initial render. Use when downstream
	// daemons are not yet up at boot and a SIGHUP would race with their
	// own startup.
	SkipFirstHook bool
	// Async, when true, dispatches subsequent renders and hooks onto a
	// dedicated latest-wins worker goroutine so disk fsync and slow hooks
	// never block Manager's single writer goroutine. The initial render
	// still runs synchronously before Wire returns.
	Async bool
}

func (o *Options) applyDefaults() {
	if o.FileMode == 0 {
		o.FileMode = 0o644
	}
	if o.HookTimeout == 0 {
		o.HookTimeout = 5 * time.Second
	}
}

// Wire renders the initial snapshot synchronously, subscribes to changes,
// then reconciles the latest generation so updates during startup are not
// missed. Call cancel from outside the callbacks to unsubscribe and cancel
// the current hook. In async mode it also joins the worker; renderers and
// error callbacks must return and hooks must honor context cancellation.
func Wire[T any](
	mgr *fastconf.Manager[T],
	r Renderer[T],
	outPath string,
	opts Options,
	hooks ...Hook,
) (cancel func(), err error) {
	if mgr == nil {
		return nil, errors.New("render: nil manager")
	}
	if r == nil {
		return nil, errors.New("render: nil renderer")
	}
	if strings.TrimSpace(outPath) == "" {
		return nil, errors.New("render: empty outPath")
	}
	opts.applyDefaults()

	ctx, stop := context.WithCancel(context.Background())
	// Serialize the post-registration catch-up with callbacks. Only a
	// successful write or byte-identical render advances lastGen.
	var (
		mu        sync.Mutex
		lastGen   uint64
		lastBytes []byte
		written   bool
	)
	apply := func(snap *fastconf.State[T], initial bool) error {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil || snap == nil || snap.Value() == nil || (lastGen != 0 && snap.Generation() <= lastGen) {
			return nil
		}
		buf, rerr := callRenderer(r, snap.Value())
		if rerr != nil {
			err := fmt.Errorf("render: %w", rerr)
			opts.report(err)
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if written && bytes.Equal(buf, lastBytes) {
			lastGen = snap.Generation()
			return nil
		}
		if werr := atomicWrite(outPath, buf, opts.FileMode); werr != nil {
			err := fmt.Errorf("render: write %s: %w", outPath, werr)
			opts.report(err)
			return err
		}
		// Copy: renderers may reuse the returned buffer.
		lastGen = snap.Generation()
		lastBytes, written = bytes.Clone(buf), true
		if initial && opts.SkipFirstHook {
			return nil
		}
		for _, h := range hooks {
			if ctx.Err() != nil {
				break
			}
			if h == nil {
				continue
			}
			if herr := callHook(ctx, h, opts.HookTimeout, outPath); herr != nil {
				opts.report(fmt.Errorf("render: hook: %w", herr))
			}
		}
		return nil
	}

	// No callback can win the first write or bypass SkipFirstHook.
	if err := apply(mgr.Snapshot(), true); err != nil {
		stop()
		return nil, err
	}
	initialGen := lastGen
	update := func() { _ = apply(mgr.Snapshot(), false) }
	var done chan struct{}
	if opts.Async {
		notify := make(chan struct{}, 1)
		done = make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-ctx.Done():
					return
				case <-notify:
					_ = apply(mgr.Snapshot(), false)
				}
			}
		}()
		update = func() {
			select {
			case notify <- struct{}{}:
			default:
			}
		}
	}

	unsub := fastconf.Subscribe(mgr, func(t *T) *T { return t }, func(_, _ *T) { update() })
	if cur := mgr.Snapshot(); cur != nil && cur.Generation() > initialGen {
		update()
	}
	return sync.OnceFunc(func() {
		unsub()
		stop()
		if done != nil {
			<-done
		}
	}), nil
}

func callRenderer[T any](r Renderer[T], value *T) (buf []byte, err error) {
	defer recoverCallback("renderer", &err)
	return r.Render(value)
}

func callHook(parent context.Context, h Hook, timeout time.Duration, outPath string) (err error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	defer recoverCallback("hook", &err)
	return h(ctx, outPath)
}

func recoverCallback(stage string, err *error) {
	if recover() != nil {
		// A panic value can contain arbitrary application data or have a
		// formatting method that itself calls back into application code.
		*err = fmt.Errorf("%w in %s", fastconf.ErrPanic, stage)
	}
}

func (o *Options) report(err error) {
	if o.OnError == nil {
		return
	}
	defer func() {
		if recover() != nil {
			obs.GuardLogger(slog.Default()).Error("fastconf/render: OnError panicked")
		}
	}()
	o.OnError(err)
}

// atomicWrite uses a same-directory temporary file and rename so readers see
// only the complete old or new file, never a partial write.
func atomicWrite(outPath string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".fastconf-render-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, outPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// GoTemplate returns a Renderer that loads the named text/template file
// once and re-executes it on every snapshot. The template's data is the
// dereferenced *T (so users write `{{ .Server.Port }}`), and FuncMap can
// inject helpers (e.g. quote, indent). Pass nil FuncMap for the defaults.
func GoTemplate[T any](tmplPath string, funcs template.FuncMap) (Renderer[T], error) {
	raw, err := os.ReadFile(tmplPath)
	if err != nil {
		return nil, fmt.Errorf("render: read template %s: %w", tmplPath, err)
	}
	tpl := template.New(filepath.Base(tmplPath))
	if funcs != nil {
		tpl = tpl.Funcs(funcs)
	}
	if _, err := tpl.Parse(string(raw)); err != nil {
		return nil, fmt.Errorf("render: parse template %s: %w", tmplPath, err)
	}
	return RendererFunc[T](func(v *T) ([]byte, error) {
		var buf bytes.Buffer
		if err := tpl.Execute(&buf, v); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}), nil
}

// SignalProcess returns a Hook that reads a PID from pidFile and sends
// the signal to it. Useful for "kill -HUP nginx" style reloads.
func SignalProcess(pidFile string, sig os.Signal) Hook {
	return func(ctx context.Context, _ string) error {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return fmt.Errorf("render: read pid %s: %w", pidFile, err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 0 {
			return fmt.Errorf("render: bad pid in %s: %v", pidFile, err)
		}
		p, err := os.FindProcess(pid)
		if err != nil {
			return err
		}
		return p.Signal(sig)
	}
}

// HTTPGet returns a Hook that issues a GET to url and treats any
// 2xx/3xx response as success without following redirects. Requests time out
// after 10 seconds or when ctx is canceled. Use it to poke a webhook or kick off
// an external orchestrator after every config change. Error messages omit
// the URL. At most 64 KiB of the response is drained for connection reuse.
func HTTPGet(url string) Hook {
	client := providerhttp.HTTPClient(10 * time.Second)
	return func(ctx context.Context, _ string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return support.SafeError("render: HTTP GET request creation failed", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return support.SafeError("render: HTTP GET request failed", err)
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode >= 400 {
			return fmt.Errorf("render: HTTP GET returned status %d", resp.StatusCode)
		}
		return nil
	}
}

// ReloadSystemd runs systemctl reload for the named unit.
func ReloadSystemd(unit string) Hook {
	return func(ctx context.Context, _ string) error {
		return exec.CommandContext(ctx, "systemctl", "reload", unit).Run()
	}
}
