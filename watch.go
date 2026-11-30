package fastconf

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/coalesce"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/providerutil"
	"github.com/fastabc/fastconf/internal/watcher"
)

type dirReloadSlot struct {
	running bool
	pending bool
	reason  string
}

// startFileWatcher subscribes parent directories before loading their contents,
// so file creation and Kubernetes symlink swaps cannot slip between scan and watch.
func (m *Manager[T]) startFileWatcher(ctx context.Context) error {
	if m.opts.fsys != nil {
		m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "watch: skipped (virtual fs in use)")
		return nil
	}
	paths := staticWatchPaths(&m.opts)
	if len(paths) == 0 {
		return nil
	}
	co := coalesce.New(m.opts.coalesceWindows, func(key, reason string) {
		if m.lifetime.Err() != nil {
			return
		}
		if m.eventsPaused.Load() {
			m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "watch: event ignored (paused)", slog.String("key", key), slog.String("reason", reason))
			return
		}
		m.dirSlotsMu.Lock()
		slot := m.dirReloadSlots[key]
		if slot == nil {
			slot = &dirReloadSlot{}
			m.dirReloadSlots[key] = slot
		}
		slot.reason = reason
		if slot.running {
			slot.pending = true
			m.dirSlotsMu.Unlock()
			return
		}
		slot.running = true
		for {
			reason = slot.reason
			slot.pending = false
			if m.eventsPaused.Load() || m.lifetime.Err() != nil {
				delete(m.dirReloadSlots, key)
				m.dirSlotsMu.Unlock()
				return
			}
			m.dirSlotsMu.Unlock()
			// ctx is the manager lifetime, so the reload keeps New's context
			// values. reload already logs pipeline failures at Warn and reports
			// them on Errors; ErrClosed or a canceled lifetime only means shutdown.
			if err := m.requestReload(ctx, TriggerFile, reason, key); err != nil && !errors.Is(err, ErrClosed) && ctx.Err() == nil {
				m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "watch: reload failed", slog.String("key", key), slog.String("reason", reason), slog.Any("err", err))
			}
			m.dirSlotsMu.Lock()
			if !slot.pending || m.eventsPaused.Load() || m.lifetime.Err() != nil {
				delete(m.dirReloadSlots, key)
				m.dirSlotsMu.Unlock()
				return
			}
		}
	})
	w, err := watcher.New(paths, co)
	if err != nil {
		return fmt.Errorf("%w: start file watcher: %w", fcerr.ErrFastConf, err)
	}
	m.fileWatcher = w
	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		defer co.Stop()
		defer func() { _ = w.Close() }()
		w.Run(ctx)
	}()
	m.opts.logger.LogAttrs(ctx, slog.LevelInfo, "watch: started", slog.Any("paths", paths))
	return nil
}

// watchSourceDir runs before discovery reads a directory or its metadata.
// The watcher deduplicates paths and tracks directory replacement.
func (m *Manager[T]) watchSourceDir(ctx context.Context, dir string) {
	if m.fileWatcher == nil {
		return
	}
	select {
	case <-m.lifetime.Done():
		return
	default:
	}
	if dir = normalizeWatchPath(dir); dir == "" {
		return
	}
	if err := m.fileWatcher.AddPath(dir); err != nil {
		m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "watch: add source dir failed", slog.String("path", dir), slog.Any("err", err))
	}
}

func staticWatchPaths(o *options) []string {
	seen := map[string]struct{}{}
	out := []string{}
	add := func(p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if _, ok := seen[abs]; ok {
			return
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	// Watch root and conventional subtrees for mounts at either directory level.
	add(o.dir)
	add(filepath.Join(o.dir, "base"))
	add(filepath.Join(o.dir, "overlays"))
	for _, p := range o.watchPaths {
		add(p)
	}
	for _, e := range o.providers {
		for _, path := range e.info.WatchPaths {
			add(path)
		}
	}
	return out
}

func normalizeWatchPath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// Pause makes the manager ignore file-watcher and provider change events
// until Resume. It discards a pending overflow refresh but does not cancel
// queued or in-flight requests. Explicit Reload, Plan and History().Rollback
// still run. After Resume, explicitly Reload to catch changes made while paused.
// Notifier refreshes return ErrPaused so consumers retain unacknowledged events;
// periodic resync skips paused intervals.
func (m *Manager[T]) Pause() {
	if m != nil {
		m.eventsPaused.Store(true)
		select {
		case <-m.overflowResyncCh:
		default:
		}
	}
}

// Resume re-enables event-driven reloads after Pause.
func (m *Manager[T]) Resume() {
	if m != nil {
		m.eventsPaused.Store(false)
	}
}

// Paused reports whether event-driven reloads are paused.
func (m *Manager[T]) Paused() bool { return m != nil && m.eventsPaused.Load() }

// jitter returns d + uniform[0, d/2) so that many replicas restarting
// at the same moment do not all reconnect on the same tick.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(int64(d/2)+1))
}

// Retry timing shared by provider watches and notifier restarts. These are
// variables only so tests can shorten them; production code never changes them.
var (
	providerWatchMinDelay = 250 * time.Millisecond
	providerWatchMaxDelay = 30 * time.Second
	// providerWatchHealthy is how long a subscription or notifier run must
	// last before its end resets the backoff.
	providerWatchHealthy = 30 * time.Second
)

// errResumeGap is the ProviderError cause for a provider that resubscribed
// without honoring the requested revision (Event.Gap).
var errResumeGap = errors.New("fastconf: provider resumed with a gap; changes may have been missed")

// errWatchClosed is the ProviderError cause for a Watch channel that closed
// before the manager canceled it. contracts.Watcher reserves closing for
// cancellation, so the manager resubscribes with backoff.
var errWatchClosed = errors.New("fastconf: provider watch channel closed before cancellation")

// watchRetryDelay returns the wait before resubscribing after a stream that
// stayed open for lived. Only streams open for providerWatchHealthy reset the
// backoff, so a Watch that keeps returning short-lived channels cannot spin.
func watchRetryDelay(b *providerutil.Backoff, lived time.Duration) time.Duration {
	if lived >= providerWatchHealthy {
		b.Reset()
	}
	return b.Next()
}

// revisionTable tracks the last revision observed per provider; it is passed
// back to Watcher.Watch so a provider can pick up where it left off after
// a transient disconnect. The framework stores this state in-process only;
// the revisions reach observers on Committed.Cause.Revisions.
type revisionTable struct {
	mu   sync.Mutex
	revs map[string]string
}

func newRevisionTable() *revisionTable { return &revisionTable{revs: map[string]string{}} }

func (r *revisionTable) get(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.revs[name]
}

func (r *revisionTable) set(name, rev string) {
	if rev == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revs[name] = rev
}

// startProviderWatchers runs one subscription loop per native Watcher.
// Triggers enter the writer queue, retaining one resync token on overflow.
// Watch errors and channels that close before cancellation emit ProviderError
// and resubscribe with 250 ms–30 s exponential backoff and jitter; the backoff
// resets only after a subscription has stayed open for 30 s.
func (m *Manager[T]) startProviderWatchers(ctx context.Context) {
	for _, e := range m.opts.providers {
		w, ok := e.provider.(contracts.Watcher)
		if !ok {
			continue
		}
		m.bgWG.Add(1)
		go m.runProviderWatcher(ctx, e.provider, w)
	}
}

func (m *Manager[T]) callProviderWatch(ctx context.Context, name string, w contracts.Watcher, from string) (ch <-chan contracts.Event, err error) {
	defer func() {
		if v := recover(); v != nil {
			m.opts.logger.LogAttrs(ctx, slog.LevelError, "fastconf provider watch panic recovered",
				slog.String("provider", name), slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
			err = fmt.Errorf("%w in provider watch %q: %v", fcerr.ErrPanic, name, v)
		}
	}()
	return w.Watch(ctx, from)
}

func (m *Manager[T]) runProviderWatcher(ctx context.Context, p contracts.Provider, watcher contracts.Watcher) {
	defer m.bgWG.Done()
	backoff := providerutil.Backoff{Min: providerWatchMinDelay, Max: providerWatchMaxDelay}
	for {
		if ctx.Err() != nil {
			return
		}
		ch, err := m.callProviderWatch(ctx, p.Name(), watcher, m.providerRevisions.get(p.Name()))
		if err != nil {
			delay := backoff.Next()
			m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf provider watch error", slog.String("provider", p.Name()), slog.Any("err", err), slog.Duration("retry_in", delay))
			m.emit(ProviderError{Provider: p.Name(), Err: err})
			if !sleepCtx(ctx, jitter(delay)) {
				return
			}

			continue
		}
		if ch == nil {
			// Provider explicitly opts out of watching — exit goroutine.
			return
		}
		// A successful subscribe does not reset the backoff by itself: a
		// Watch that returns a channel and closes it at once would otherwise
		// resubscribe several times per second forever.
		started := time.Now()
		m.consumeProviderEvents(ctx, p, ch)
		// consumeProviderEvents returns when ch closes or ctx is canceled;
		// loop to resubscribe with backoff if appropriate.
		if ctx.Err() != nil {
			return
		}
		lived := time.Since(started)
		delay := watchRetryDelay(&backoff, lived)
		m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf provider watch closed", slog.String("provider", p.Name()), slog.Duration("lived", lived), slog.Duration("retry_in", delay))
		m.emit(ProviderError{Provider: p.Name(), Err: errWatchClosed})
		if !sleepCtx(ctx, jitter(delay)) {
			return
		}
	}
}

func (m *Manager[T]) consumeProviderEvents(ctx context.Context, p contracts.Provider, ch <-chan contracts.Event) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Revision != "" {
				m.providerRevisions.set(p.Name(), ev.Revision)
			}
			if ev.Gap {
				// The provider could not resume from the revision we asked
				// for; changes in between may have been missed. The reload
				// below catches up, the metric records the gap.
				m.emit(ProviderError{Provider: p.Name(), Err: errResumeGap})
				m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf provider resumed with a gap", slog.String("provider", p.Name()), slog.String("revision", ev.Revision))
			}
			if m.eventsPaused.Load() {
				m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "fastconf provider event ignored (watch paused)", slog.String("provider", p.Name()), slog.String("reason", ev.Reason))
				continue
			}
			reason := "provider:" + p.Name()
			if ev.Reason != "" {
				var sb strings.Builder
				sb.WriteString("provider:")
				sb.WriteString(p.Name())
				sb.WriteByte(':')
				sb.WriteString(ev.Reason)
				reason = sb.String()
			}
			req := reloadRequest{trigger: TriggerProvider, reason: reason}
			select {
			case m.reloadCh <- req:
				// Fire-and-forget: doneCh is nil for provider-triggered reloads.
				// runReloadRequest checks doneCh != nil before sending.
			default:
				// Coalesce dropped triggers. Taking the token before Load lets
				// an overflow during that Load schedule another refresh.
				select {
				case m.overflowResyncCh <- struct{}{}:
				default:
				}
				m.emit(EventDropped{Source: p.Name()})
				m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf provider event dropped (queue full)", slog.String("provider", p.Name()), slog.String("reason", ev.Reason))
			}
		}
	}
}

// sleepCtx returns false if the context is canceled. Provider watchers,
// notifiers and periodic resync use it for backoff and interval waits.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// WithNotifier appends a notification consumer owned by the Manager lifetime.
// Load ignores it. Consumers should use refresh's result before acknowledging.
// A refresh requested while paused returns ErrPaused; consumers must retry it.
func WithNotifier(n contracts.Notifier) Option {
	return func(o *options) {
		if n == nil {
			o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithNotifier: nil notifier", fcerr.ErrFastConf))
			return
		}
		o.notifiers = append(o.notifiers, n)
	}
}

// WithResync periodically reloads to repair missed notifications. Zero disables
// reconciliation; Load ignores it. The interval must not be negative.
func WithResync(interval time.Duration) Option {
	return func(o *options) {
		if interval < 0 {
			o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithResync: negative interval", fcerr.ErrFastConf))
			return
		}
		o.resyncInterval = interval
	}
}

var errNotifierStopped = errors.New("fastconf: notifier stopped")

func (m *Manager[T]) startNotifiers(ctx context.Context) {
	for i, n := range m.opts.notifiers {
		name := fmt.Sprintf("notify[%d]", i)
		if named, ok := n.(interface{ Name() string }); ok {
			name = "notify:" + named.Name()
		}
		m.bgWG.Add(1)
		go m.runNotifier(ctx, n, name)
	}
	if m.opts.resyncInterval > 0 {
		m.bgWG.Add(1)
		go m.runResync(ctx)
	}
}
func (m *Manager[T]) runNotifier(ctx context.Context, n contracts.Notifier, name string) {
	defer m.bgWG.Done()
	backoff := providerutil.Backoff{Min: providerWatchMinDelay, Max: providerWatchMaxDelay}
	refresh := func(work context.Context) error {
		if m.Paused() {
			return ErrPaused
		}
		return m.requestReload(work, TriggerNotify, name, "")
	}
	for ctx.Err() == nil {
		started := time.Now()
		err := callNotifier(ctx, n, refresh)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errNotifierStopped
		}
		m.emit(ProviderError{Provider: name, Err: err})
		m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf notifier stopped", slog.String("provider", name), slog.Any("err", err))
		if !sleepCtx(ctx, jitter(watchRetryDelay(&backoff, time.Since(started)))) {
			return
		}
	}
}
func callNotifier(ctx context.Context, n contracts.Notifier, refresh func(context.Context) error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w in notifier: %v", fcerr.ErrPanic, v)
		}
	}()
	return n.Run(ctx, refresh)
}
func (m *Manager[T]) runResync(ctx context.Context) {
	defer m.bgWG.Done()
	interval := m.opts.resyncInterval
	for {
		delay := interval
		if spread := interval / 5; spread > 0 {
			extra := time.Duration(rand.Int64N(int64(spread)))
			if interval <= time.Duration(1<<63-1)-extra {
				delay += extra
			}
		}
		if !sleepCtx(ctx, delay) {
			return
		}
		if m.Paused() {
			continue
		}
		if err := m.requestReload(ctx, TriggerResync, "resync", ""); errors.Is(err, ErrClosed) {
			return
		}
	}
}
