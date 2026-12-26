package fastconf

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/internal/fcerr"
)

// Reload synchronously reloads sources, preserving the published state on failure.
// WithOverride adds a copied one-shot layer; WithReason sets the audit reason;
// WithAfterReload runs a callback on the writer goroutine after success.
// Do not mutate override input concurrently with this call.
func (m *Manager[T]) Reload(ctx context.Context, opts ...ReloadOption) error {
	if m == nil {
		return ErrClosed
	}
	select {
	case <-m.lifetime.Done():
		return fcerr.ErrClosed
	default:
	}
	cfg := reloadConfig{reason: "manual"}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		opt(&cfg)
	}
	if cfg.err != nil {
		return cfg.err
	}
	if cfg.override == nil && cfg.afterReload == nil {
		return m.requestReload(ctx, TriggerManual, cfg.reason, "")
	}
	reason := cfg.reason
	var extra []stagedLayer
	if cfg.override != nil {
		extra = append(extra, stagedLayer{
			src: SourceRef{
				Path:     "override://once",
				Kind:     LayerOverride,
				Priority: rankOffsetOverride,
			},
			class: classOverride,
			data:  cfg.override,
		})
		reason = overrideReloadReason(reason)
	}
	return m.submitAndWait(ctx, reloadRequest{
		ctx:     ctx,
		trigger: TriggerManual,
		reason:  reason,
		run: func(pipeCtx context.Context) error {
			if err := m.reload(pipeCtx, TriggerManual, reason, "", extra...); err != nil {
				return err
			}
			var callbackErr error
			for _, fn := range cfg.afterReload {
				// A panic must not prevent later callbacks from committing their sources.
				func() {
					defer recoverPanic(pipeCtx, m.opts.logger, "WithAfterReload", &callbackErr)
					fn()
				}()
			}
			return callbackErr
		},
	})
}

// ReloadOption tunes a single Reload invocation. nil values are ignored.
type ReloadOption func(*reloadConfig)

type reloadConfig struct {
	reason      string
	override    map[string]any
	afterReload []func()
	err         error
}

// WithOverride adds a one-shot layer above all sources. Values must be JSON-serializable.
// Reload copies the map while applying options; do not mutate it concurrently with
// Reload. After Reload returns, callers may mutate or reuse it. Later reloads use
// natural sources again. See docs/cookbook/runtime/reload-policy.md.
func WithOverride(override map[string]any) ReloadOption {
	return func(c *reloadConfig) {
		copied, err := encodeJSONTree(override)
		if err != nil {
			c.err = fmt.Errorf("%w: WithOverride: %v", fcerr.ErrDecode, err)
			return
		}
		c.override = copied
	}
}

// WithReason overrides the default "manual" reason tag stamped on
// the audit / metric / log lines this reload emits.
func WithReason(reason string) ReloadOption {
	return func(c *reloadConfig) {
		if reason != "" {
			c.reason = reason
		}
	}
}

// WithAfterReload calls fn on the manager's writer goroutine after this Reload
// succeeds, before any other reload, file event or rollback runs. Success
// includes a reload whose result equals the published state. fn is not called
// when the reload fails or never starts. Non-nil callbacks run in option order,
// even if one panics. Reload returns ErrPanic after running the remaining callbacks
// and leaves the published state in place. Keep fn short and non-blocking, and
// do not call Manager methods from it.
func WithAfterReload(fn func()) ReloadOption {
	return func(c *reloadConfig) {
		if fn != nil {
			c.afterReload = append(c.afterReload, fn)
		}
	}
}

func overrideReloadReason(reason string) string {
	if reason == "manual" {
		return "override"
	}
	return reason
}

// reload runs one pipeline with reload and stage observation. trigger and
// reason are stamped on a published cause; key identifies the watched
// directory, if any; extra layers join the normal priority order.
func (m *Manager[T]) reload(ctx context.Context, trigger ReloadTrigger, reason, key string, extra ...stagedLayer) error {
	start := time.Now()
	if m.hasObservers() {
		m.emit(ReloadStarted{Reason: reason, Trigger: trigger})
	}
	m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "fastconf reload start", slog.String("reason", reason))

	ctx, root := m.startSpan(ctx, "fastconf.reload")
	root.SetAttribute("reason", reason)
	root.SetAttribute("trigger", string(trigger))
	root.SetAttribute("generation", int64(m.state.Load().Generation()))
	defer root.End()

	var assembly assemblyResult
	var onDir func(string)
	if m.fileWatcher != nil {
		onDir = func(dir string) { m.watchSourceDir(ctx, dir) }
	}
	_, err := m.runTimedStage(ctx, trigger, "fastconf.assemble", func(ctx context.Context, sp Span) (err error) {
		assembly, err = m.assembleForReload(ctx, "", onDir, m.acceptedInputFingerprint, extra...)
		if err == nil {
			sp.SetAttribute("layers", int64(len(assembly.staged)))
		}
		return err
	})
	if err != nil {
		root.RecordError(err)
		m.emitReload(reason, trigger, time.Since(start), err)
		m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf reload assemble_failed", slog.String("reason", reason), slog.Any("err", err))
		return err
	}
	_, err = m.runTimedStage(ctx, trigger, "fastconf.commit", func(ctx context.Context, _ Span) error {
		return m.commit(ctx, assembly, trigger, reason, key)
	})
	if err != nil {
		root.RecordError(err)
		m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf reload commit_failed", slog.String("reason", reason), slog.Any("err", err))
	}
	m.emitReload(reason, trigger, time.Since(start), err)
	return err
}

// reloadChanCap bounds pending work. Provider overflow retains one resync token;
// manual and coalesced file reloads wait for space or cancellation.
const reloadChanCap = 16

// reloadRequest carries caller cancellation through the writer and pipeline.
// A nil ctx from watcher triggers uses the manager lifetime; hooks without a
// context must return before the writer can finish.
// trigger is the bounded classification of reason; every non-test producer
// sets it (see ReloadTrigger).
type reloadRequest struct {
	ctx     context.Context
	trigger ReloadTrigger
	reason  string
	key     string                      // optional: parent dir for fs-driven reloads (audit dim)
	run     func(context.Context) error // if non-nil, called instead of m.reload (e.g. rollback)
	doneCh  chan error
}

// requestReload queues work with the caller's context and waits for its result,
// ErrClosed, or cancellation. Cancellation also reaches the in-flight pipeline.
func (m *Manager[T]) requestReload(ctx context.Context, trigger ReloadTrigger, reason, key string) error {
	return m.submitAndWait(ctx, reloadRequest{trigger: trigger, reason: reason, key: key})
}

func (m *Manager[T]) submitAndWait(ctx context.Context, req reloadRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-m.lifetime.Done():
		return fcerr.ErrClosed
	default:
	}
	if req.ctx == nil {
		req.ctx = ctx
	}
	if req.doneCh == nil {
		req.doneCh = make(chan error, 1)
	}
	select {
	case m.reloadCh <- req:
	case <-m.lifetime.Done():
		return fcerr.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.doneCh:
		return err
	case <-m.lifetime.Done():
		return fcerr.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// rejectPendingReloads drains any already-enqueued reload requests and
// signals their waiters with fcerr.ErrClosed so Close never strands callers.
func (m *Manager[T]) rejectPendingReloads() {
	for {
		select {
		case req := <-m.reloadCh:
			if req.doneCh != nil {
				req.doneCh <- fcerr.ErrClosed
			}
		default:
			return
		}
	}
}

// reloadLoop is the single writer goroutine. It serializes every
// reload request so that no two reload pipelines ever interleave.
func (m *Manager[T]) reloadLoop() {
	defer m.bgWG.Done()
	for {
		select {
		case <-m.lifetime.Done():
			m.rejectPendingReloads()
			return
		default:
		}
		// Prefer an ordinary request when both queues are ready. At most one
		// compensating reload runs between ordinary requests, avoiding starvation.
		select {
		case req := <-m.reloadCh:
			m.runReloadRequest(req)
		default:
			select {
			case <-m.lifetime.Done():
				m.rejectPendingReloads()
				return
			case req := <-m.reloadCh:
				m.runReloadRequest(req)
			case <-m.overflowResyncCh:
				m.runOverflowResync()
				continue
			}
		}
		select {
		case <-m.overflowResyncCh:
			m.runOverflowResync()
		default:
		}
	}
}

func (m *Manager[T]) runOverflowResync() {
	// A failed refresh preserves the old state and reports through Errors; do
	// not spin retrying invalid input. Resume requires an explicit Reload.
	if m.eventsPaused.Load() || m.lifetime.Err() != nil {
		return
	}
	m.runReloadRequest(reloadRequest{trigger: TriggerProvider, reason: "provider:resync"})
}

func (m *Manager[T]) runReloadRequest(req reloadRequest) {
	pipeCtx := req.ctx
	if pipeCtx == nil {
		pipeCtx = m.lifetime
	}
	// Preserve caller deadlines/values and cancel in-flight work on shutdown.
	pipeCtx, cancel := context.WithCancel(pipeCtx)
	stop := context.AfterFunc(m.lifetime, cancel)
	err := pipeCtx.Err()
	if err == nil {
		// AfterFunc may not have run yet when shutdown already canceled
		// lifetime. Skip queued work, including context-free apply hooks.
		err = m.lifetime.Err()
	}
	// started is false when the request's context ended, or the manager
	// closed, before the writer reached it.
	started := err == nil
	if started {
		err = m.execReloadRequest(pipeCtx, req)
	}
	stop()
	cancel()
	// A request that never ran is not a reload failure: its caller already
	// receives the context error from submitAndWait, and publishing it would
	// evict real failures from the bounded channel.
	if err != nil && started {
		m.publishReloadError(req.trigger, req.reason, err)
	}
	if req.doneCh != nil {
		req.doneCh <- err
	}
}

// execReloadRequest runs one started request. Pipeline stages name their own
// panics; this recovers the rest (Plan assembly, rollback, tracers) so a panic
// fails the request instead of the process.
func (m *Manager[T]) execReloadRequest(ctx context.Context, req reloadRequest) (err error) {
	defer recoverPanic(ctx, m.opts.logger, string(req.trigger)+" request", &err)
	if req.run != nil {
		return req.run(ctx)
	}
	return m.reload(ctx, req.trigger, req.reason, req.key)
}

// Errors reports failed reloads, plans and rollbacks that the writer ran,
// including errors also returned synchronously and cancellations that reached
// running work. Argument errors rejected before enqueueing and requests whose
// context ended (or whose manager closed) before the writer started them are
// excluded; their callers receive the error directly. The bounded channel
// evicts the oldest error on overflow and closes during Close. A nil Manager
// returns a closed channel.
func (m *Manager[T]) Errors() <-chan ReloadError {
	if m == nil {
		return closedErrCh
	}
	return m.errorsCh
}

func (m *Manager[T]) publishReloadError(trigger ReloadTrigger, reason string, err error) {
	if err == nil {
		return
	}
	// Only the reload goroutine (reloadLoop, and subscriber callbacks it
	// runs) publishes, so no send can race Close's close(errorsCh).
	re := fcerr.ReloadError{Err: err, Reason: reason, Trigger: trigger, At: time.Now()}
	for {
		select {
		case m.errorsCh <- re:
			return
		default:
		}
		select {
		case <-m.errorsCh:
		default:
		}
	}
}

// closedErrCh is returned by Errors() on a nil manager, avoiding a per-call
// allocation.
var closedErrCh = func() chan ReloadError {
	ch := make(chan ReloadError)
	close(ch)
	return ch
}()

const errorsChanCap = 16

// commit publishes a changed typed value or resolved-secret path set. key is the
// watched directory for file-triggered reloads and is empty for other callers.
func (m *Manager[T]) commit(ctx context.Context, assembly assemblyResult, trigger ReloadTrigger, reason, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if assembly.inputFingerprint != ([32]byte{}) && assembly.inputFingerprint == m.acceptedInputFingerprint {
		m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "fastconf reload skipped: identical inputs", slog.String("reason", reason))
		return nil
	}
	pipeline, typedValueHash, err := m.runPipeline(ctx, assembly, trigger, reason, false)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	prev := m.state.Load()
	// File decoders may register replacements while the deferred decode runs.
	// Never associate such a mixed result with the earlier input generation.
	if assembly.codecGeneration != codec.Generation() {
		assembly.inputFingerprint = [32]byte{}
	}
	valueChanged := prev == nil || prev.Hash() != typedValueHash
	publish := valueChanged || !slices.EqualFunc(prev.resolvedSecretPaths, pipeline.resolvedSecretPaths, slices.Equal[[]string])
	activate := m.opts.applier != nil && (valueChanged || m.opts.applyOnEqual)
	var next *State[T]
	if publish || activate {
		generation := prev.Generation()
		if publish {
			generation++
		}
		next = m.newState(pipeline, typedValueHash, generation, ReloadCause{
			Reason:    reason,
			Trigger:   trigger,
			Revisions: collectProviderRevisions(pipeline.sources),
			Tenant:    m.tenant,
			WatchDir:  key,
		})
	}
	if activate {
		if err := m.apply(ctx, prev, next); err != nil {
			return err
		}
	}
	// A successful activation can already be externally visible. Finish the
	// commit even if the caller stopped waiting during activation.
	m.acceptedInputFingerprint = assembly.inputFingerprint
	if !publish {
		m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "fastconf reload skipped: identical hash", slog.String("reason", reason))
		return nil
	}
	m.publishSnapshot(ctx, prev, next, reason)
	if valueChanged {
		m.notifySubscribers(ctx, prev, next)
	}
	return nil
}

func (m *Manager[T]) apply(ctx context.Context, prev, next *State[T]) error {
	_, err := m.runTimedStage(ctx, next.cause.Trigger, "fastconf.apply", func(ctx context.Context, sp Span) error {
		setStageAttributes(sp, "apply", len(m.stages), next.cause.Reason)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := m.runApplier(ctx, prev, next); err != nil {
			return fmt.Errorf("%w: %w", ErrApply, err)
		}
		return nil
	})
	return err
}

func (m *Manager[T]) runApplier(ctx context.Context, prev, next *State[T]) (err error) {
	defer recoverPanic(ctx, m.opts.logger, "apply", &err)
	cause := next.Cause()
	return m.opts.applier(ctx, prev.Value(), next.Value(), ApplyInfo{
		Trigger: cause.Trigger, Reason: cause.Reason,
		Generation: next.Generation(), Revisions: cause.Revisions,
	})
}

func (m *Manager[T]) publishSnapshot(ctx context.Context, prev, next *State[T], reason string) {
	next.cause.At = time.Now()
	m.state.Store(next)
	if m.history != nil {
		m.historyMu.Lock()
		if prev != nil {
			m.history.Push(prev)
		}
		m.historyMu.Unlock()
	}
	m.opts.logger.LogAttrs(ctx, slog.LevelInfo, "fastconf reload swap", slog.String("reason", reason), slog.Uint64("generation", next.Generation()), slog.Int("layers", next.sourceCount()))
	if m.hasObservers() {
		var prevGen uint64
		if prev != nil {
			prevGen = prev.Generation()
		}
		m.emit(Committed{
			Prev:   prevGen,
			Next:   next.Generation(),
			Cause:  next.Cause(),
			Layers: next.sourceCount(),
			Diff:   lazyDiff(prev, next),
		})
	}
}

// ReloadTrigger is a bounded classification of what started a reload, plan or
// rollback. Unlike ReloadCause.Reason, which can embed file paths, provider
// event text or a WithReason value, it takes only the Trigger* values below
// (new values may be added in later minor releases), so it is safe as a metric
// label or audit dimension.
type ReloadTrigger = fcerr.Trigger

// ReloadTrigger values.
const (
	// TriggerInitial is the first load performed by New or Load.
	TriggerInitial ReloadTrigger = "initial"
	// TriggerManual is Manager.Reload, with or without WithOverride or WithReason.
	TriggerManual ReloadTrigger = "manual"
	// TriggerFile is a coalesced file-watcher event or watcher error.
	TriggerFile ReloadTrigger = "file"
	// TriggerProvider is a provider Watch event, or the compensating refresh
	// after provider events were dropped ("provider:resync").
	TriggerProvider ReloadTrigger = "provider"
	// TriggerNotify is a refresh requested by a WithNotifier consumer.
	TriggerNotify ReloadTrigger = "notify"
	// TriggerResync is the periodic reconciliation configured by WithResync.
	TriggerResync ReloadTrigger = "resync"
	// TriggerRollback is History.Rollback.
	TriggerRollback ReloadTrigger = "rollback"
	// TriggerPlan is Manager.Plan. It appears on PlanResult.Proposed and on
	// Errors entries for failed plans; plans never publish.
	TriggerPlan ReloadTrigger = "plan"
)

// ReloadCause is the audit-friendly explanation of a successful commit.
// It is carried by the Committed observer event and surfaced on State[T].Cause so
// downstream tooling can trace an in-process change back to the event
// (file change, provider push, Reload) that drove it.
type ReloadCause struct {
	// Reason mirrors the request reason: "initial", "load", "plan", "manual",
	// "override", a WithReason value, "rollback", "resync", "provider:resync",
	// "provider:<name>[:<event reason>]", "notify:<name>" or "notify[<i>]",
	// and for file events a comma-joined "fs:<op>:<path>" / "fs-error:<msg>"
	// list. File and provider reasons embed paths or provider-supplied text,
	// so they are unbounded: use Trigger as a metric dimension instead.
	Reason string
	// Trigger classifies Reason into a bounded set of values; see
	// ReloadTrigger. It is empty only for hand-built causes.
	Trigger ReloadTrigger
	// At is the snapshot commit time, or the preview time for Plan.
	At time.Time
	// Revisions records unambiguous provider-name revisions at assembly.
	// A name shared by multiple providers is omitted; use Sources for
	// the per-layer revisions. Empty for plain file-only configurations.
	Revisions map[string]string
	// Tenant is the WithTenant id; empty unless the manager was tagged.
	Tenant string
	// WatchDir, when non-empty, identifies the watched parent directory whose
	// fsnotify event burst triggered this reload. Populated only for
	// file-system driven reloads (the coalescer keys bursts by parent
	// dir); empty for watcher errors ("fs-error:..."), manual,
	// provider-driven, initial and rollback commits.
	WatchDir string
}

// collectProviderRevisions keeps unique name/revision pairs. Never assign
// one source's revision to a display name shared by multiple registrations.
func collectProviderRevisions(sources []SourceRef) map[string]string {
	var out map[string]string
	var seen map[string]struct{}
	for _, s := range sources {
		if s.Kind != LayerProvider {
			continue
		}
		name, _ := strings.CutPrefix(s.Path, providerPathPrefix)
		if _, exists := seen[name]; exists {
			delete(out, name)
			continue
		}
		if seen == nil {
			seen = make(map[string]struct{})
		}
		seen[name] = struct{}{}
		if s.Revision != "" {
			if out == nil {
				out = make(map[string]string)
			}
			out[name] = s.Revision
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

const providerPathPrefix = "provider://"
