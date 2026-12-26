package fastconf

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/fastabc/fastconf/internal/fcerr"
)

// ErrUnknownGeneration means a rollback target is not a retained snapshot.
var ErrUnknownGeneration = fcerr.New("fastconf: unknown generation")

// ErrHistoryDisabled means history retention is not enabled.
var ErrHistoryDisabled = fcerr.New("fastconf: history disabled")

// History exposes the snapshots retained by WithHistory. It returns nil
// when WithHistory was not configured.
func (m *Manager[T]) History() *History[T] {
	if m == nil || m.history == nil {
		return nil
	}
	return &History[T]{m: m}
}

// History lists and restores retained snapshots. Obtain it from
// Manager.History.
type History[T any] struct {
	m *Manager[T]
}

// List returns the retained snapshots, oldest first. The current snapshot
// is not included.
func (h *History[T]) List() []*State[T] {
	if h == nil || h.m == nil {
		return nil
	}
	h.m.historyMu.Lock()
	defer h.m.historyMu.Unlock()
	return h.m.history.Snapshot()
}

// Rollback republishes target as a new generation. target must be one of
// the snapshots List returns and still be retained when the writer executes the
// request. Concurrent commits can evict it; in that case ErrUnknownGeneration
// is returned without publication. The registered applier must accept the target
// before publication. Rollback does not change the underlying sources.
//
// ctx bounds the wait for the writer, which may be busy with an earlier reload
// such as a slow provider Load. If ctx ends before the writer starts the
// rollback, it is not applied and ctx's error is returned. If ctx ends after
// activation starts, the caller may stop waiting before the writer finishes.
// Inspect the live generation and host runtime before retrying.
func (h *History[T]) Rollback(ctx context.Context, target *State[T]) error {
	if h == nil || h.m == nil {
		return ErrHistoryDisabled
	}
	m := h.m
	if target == nil {
		return fmt.Errorf("%w: nil target", ErrUnknownGeneration)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.submitAndWait(ctx, reloadRequest{
		ctx:     ctx,
		trigger: TriggerRollback,
		reason:  "rollback",
		run: func(runCtx context.Context) error {
			return m.applyRollback(runCtx, target)
		},
	})
}

func (m *Manager[T]) applyRollback(ctx context.Context, target *State[T]) (err error) {
	// Check membership on the writer, not before enqueueing: a preceding commit
	// may have evicted the target while this request waited in the queue.
	m.historyMu.Lock()
	found := m.history.Find(func(s *State[T]) bool { return s == target })
	m.historyMu.Unlock()
	if found == nil {
		return fmt.Errorf("%w: generation %d not in history", ErrUnknownGeneration, target.Generation())
	}
	prev := m.state.Load()
	cause := ReloadCause{
		Reason:    "rollback",
		Trigger:   TriggerRollback,
		Revisions: target.cause.Revisions,
		Tenant:    m.tenant,
	}
	next := republishState(target, prev.Generation()+1, cause)
	if m.opts.applier != nil {
		if m.hasObservers() {
			start := time.Now()
			m.emit(ReloadStarted{Reason: cause.Reason, Trigger: cause.Trigger})
			defer func() { m.emitReload(cause.Reason, cause.Trigger, time.Since(start), err) }()
		}
		if err := m.apply(ctx, prev, next); err != nil {
			return err
		}
	}
	// The live state no longer reflects the last reload's inputs.
	m.acceptedInputFingerprint = [32]byte{}
	m.publishSnapshot(ctx, prev, next, "rollback")
	m.notifySubscribers(ctx, prev, next)
	if prev != nil {
		m.opts.logger.LogAttrs(ctx, slog.LevelInfo, "fastconf rollback", slog.Uint64("from", prev.Generation()), slog.Uint64("to", next.Generation()))
	}
	return nil
}

// ring is a fixed-size FIFO of pointers used by Manager to retain recent
// snapshots for rollback (ring[State[T]]). It is not safe for concurrent
// use; callers (Manager.historyMu) synchronise access.
type ring[E any] struct {
	cap   int
	items []*E
	head  int
	size  int
}

// newRing returns a fresh ring with the given capacity. cap <= 0 yields
// nil so callers can treat history as a nil-safe opt-in.
func newRing[E any](cap int) *ring[E] {
	if cap <= 0 {
		return nil
	}
	return &ring[E]{cap: cap, items: make([]*E, cap)}
}

// Push inserts item at the tail. When the ring is full the oldest
// element is evicted (wrap-around).
func (r *ring[E]) Push(item *E) {
	if r == nil {
		return
	}
	tail := (r.head + r.size) % r.cap
	r.items[tail] = item
	if r.size < r.cap {
		r.size++
	} else {
		r.head = (r.head + 1) % r.cap
	}
}

// Snapshot returns a freshly allocated slice with the live items,
// oldest first. Callers may iterate without holding the ring lock.
func (r *ring[E]) Snapshot() []*E {
	if r == nil {
		return nil
	}
	out := make([]*E, r.size)
	for i := 0; i < r.size; i++ {
		out[i] = r.items[(r.head+i)%r.cap]
	}
	return out
}

// Find returns the first item satisfying pred (oldest first). Rollback uses
// it to check the target's membership by pointer identity without allocating
// a snapshot slice. Returns nil when no item matches or pred is nil.
func (r *ring[E]) Find(pred func(*E) bool) *E {
	if r == nil || pred == nil {
		return nil
	}
	for i := 0; i < r.size; i++ {
		s := r.items[(r.head+i)%r.cap]
		if s != nil && pred(s) {
			return s
		}
	}
	return nil
}
