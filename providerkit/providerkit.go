// Package providerkit provides reusable helpers for built-in, optional-module
// and custom FastConf providers: bounded reads, sanitized error wrappers,
// context-aware load gates, redirect-safe HTTP clients, streaming document
// caches, nonblocking event offers, polling error reporters and retry backoff.
package providerkit

import (
	"context"
	"maps"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
)

// Latest retains the most recently decoded streaming document. Callers must
// not mutate a stored map; Snapshot copies its top level and the manager
// deep-clones it before merging. The zero value is a stale, empty snapshot.
type Latest struct {
	mu       sync.RWMutex
	value    map[string]any
	revision string
	loaded   bool
}

// Store accepts a document and retains the last non-empty revision.
func (l *Latest) Store(value map[string]any, revision string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.value, l.loaded = value, true
	if revision != "" {
		l.revision = revision
	}
}

// Snapshot returns the latest document metadata and a shallow map copy.
func (l *Latest) Snapshot() contracts.Snapshot {
	l.mu.RLock()
	defer l.mu.RUnlock()
	value := maps.Clone(l.value)
	if value == nil {
		value = map[string]any{}
	}
	return contracts.Snapshot{Map: value, Revision: l.revision, Stale: !l.loaded}
}

// Offer attempts a nonblocking event send; false reports a full channel.
func Offer(ch chan<- contracts.Event, ev contracts.Event) bool {
	select {
	case ch <- ev:
		return true
	default:
		return false
	}
}

// GraftAt wraps inner below root, or returns inner when root is empty.
func GraftAt(inner map[string]any, root []string) map[string]any {
	if len(root) == 0 {
		return inner
	}
	out := map[string]any{}
	confmap.Set(out, root, inner)
	return out
}

// SetEnvValue writes a matching environment key to the path chosen by replacer.
func SetEnvValue(dst map[string]any, key, value, prefix string, replacer interface{ Replace(string) string }, coerce bool) {
	key, ok := strings.CutPrefix(key, prefix)
	if !ok || key == "" {
		return
	}
	if path := replacer.Replace(key); path != "" {
		confmap.SetDotted(dst, path, MaybeCoerce(value, coerce))
	}
}

// MaybeCoerce converts scalar strings only when enabled.
func MaybeCoerce(s string, enabled bool) any {
	if !enabled {
		return s
	}
	return confmap.Coerce(s, confmap.CoerceOptions{IgnoreCase: true})
}

// Backoff doubles Min up to Max; callers must set 0 < Min <= Max.
// It is owned by one retry loop.
type Backoff struct{ Min, Max, cur time.Duration }

// Next returns Min first, then doubles each delay up to Max.
func (b *Backoff) Next() time.Duration {
	if b.cur == 0 {
		b.cur = b.Min
	}
	d := b.cur
	if b.cur >= b.Max-b.cur {
		b.cur = b.Max
	} else {
		b.cur *= 2
	}
	return d
}

// NextWithJitter returns Next plus uniform jitter in [0, d/2] so concurrent
// workers do not reconnect in lockstep.
func (b *Backoff) NextWithJitter() time.Duration {
	d := b.Next()
	if d <= 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(int64(d/2)+1))
}

// Wait resets the backoff when lived >= healthyWindow (if positive), then
// sleeps for NextWithJitter or returns false if ctx is canceled.
func (b *Backoff) Wait(ctx context.Context, lived, healthyWindow time.Duration) bool {
	if healthyWindow > 0 && lived >= healthyWindow {
		b.Reset()
	}
	t := time.NewTimer(b.NextWithJitter())
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Reset makes the next delay Min again.
func (b *Backoff) Reset() { b.cur = 0 }
