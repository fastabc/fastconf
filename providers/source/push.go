package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/support"
)

// Push implements contracts.Provider for documents pushed in memory by an
// external control plane. Apply validates a candidate through a synchronous
// reload and keeps it only when that reload succeeds; other reloads always see
// the last committed document.
type Push struct {
	name         string
	priority     int
	maxBodyBytes int64

	applyGate support.LoadGate
	mu        sync.RWMutex
	committed pushDoc
}

type pushDoc struct {
	contentType string
	data        []byte
	rev         string
}

// pushCandidateKey scopes a staged candidate to one Push and one reload.
type pushCandidateKey struct{ p *Push }

type pushCandidate struct {
	doc    pushDoc
	loaded atomic.Bool
}

// NewPush copies the initial document into a Push. contentType accepts the same
// hints as NewBytes; empty data is an empty layer. The default priority is
// contracts.PriorityKV, so env and CLI providers override pushed values.
func NewPush(name, contentType string, data []byte) *Push {
	return &Push{
		name:         name,
		priority:     contracts.PriorityKV,
		maxBodyBytes: contracts.DefaultMaxBodyBytes,
		applyGate:    support.NewLoadGate(),
		committed:    newPushDoc(contentType, data, ""),
	}
}

// WithPriority returns p with priority overridden.
func (p *Push) WithPriority(prio int) *Push { p.priority = prio; return p }

// WithMaxBodyBytes limits each document before it is decoded. Zero restores the
// 4 MiB default.
func (p *Push) WithMaxBodyBytes(n int64) *Push { p.maxBodyBytes = n; return p }

// Name implements contracts.Provider.
func (p *Push) Name() string { return p.name }

// Describe implements contracts.Describer.
func (p *Push) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: p.priority}
}

// Load implements contracts.Provider. Inside Apply's reload it returns the
// staged candidate; otherwise it returns the last committed document.
func (p *Push) Load(ctx context.Context) (contracts.Snapshot, error) {
	cand, _ := ctx.Value(pushCandidateKey{p}).(*pushCandidate)
	var doc pushDoc
	if cand != nil {
		doc = cand.doc
	} else {
		p.mu.RLock()
		doc = p.committed
		p.mu.RUnlock()
	}
	if err := p.checkSize(doc.data); err != nil {
		return contracts.Snapshot{}, err
	}
	// A decoder may modify its input. Keep the stored document immutable.
	snap, err := snapshotFrom(p.name, bytes.Clone(doc.data), doc.contentType, doc.rev, nil, codec.ByContentType)
	if err == nil && cand != nil {
		cand.loaded.Store(true)
	}
	return snap, err
}

// Apply stages a copy of data and calls reload with a context that makes Load
// return it. reload must run Manager.Reload with that context and pass commitCandidate
// through fastconf.WithAfterReload, which commits the candidate on the manager's
// writer goroutine only after the reload succeeds. Apply returns the reload
// error unchanged. If reload reports success without loading the candidate or
// calling commitCandidate, Apply returns a wiring error. An empty rev uses a content hash.
//
// If ctx ends while the reload runs, the returned context error does not tell
// whether the candidate was committed. Do not call Apply from Manager
// appliers, subscribers, observers or WithAfterReload callbacks.
func (p *Push) Apply(ctx context.Context, contentType string, data []byte, rev string,
	reload func(ctx context.Context, commitCandidate func()) error) error {
	if reload == nil {
		return fmt.Errorf("push source %q: nil reload function", p.name)
	}
	if err := p.checkSize(data); err != nil {
		return err
	}
	if err := p.applyGate.Acquire(ctx); err != nil {
		return err
	}
	defer p.applyGate.Release()

	cand := &pushCandidate{doc: newPushDoc(contentType, data, rev)}
	var committed atomic.Bool
	commitCandidate := func() {
		if !cand.loaded.Load() {
			return
		}
		p.mu.Lock()
		p.committed = cand.doc
		p.mu.Unlock()
		committed.Store(true)
	}
	if err := reload(context.WithValue(ctx, pushCandidateKey{p}, cand), commitCandidate); err != nil {
		return err
	}
	if !cand.loaded.Load() {
		return fmt.Errorf("push source %q: reload did not load candidate; pass the Apply context to Reload", p.name)
	}
	if !committed.Load() {
		return fmt.Errorf("push source %q: %w", p.name, errNotCommitted)
	}
	return nil
}

var errNotCommitted = errors.New("reload succeeded without calling commitCandidate; pass it to fastconf.WithAfterReload")

func (p *Push) checkSize(data []byte) error {
	limit := p.maxBodyBytes
	if limit <= 0 {
		limit = contracts.DefaultMaxBodyBytes
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("push source %q: %w: limit=%d bytes", p.name, contracts.ErrTooLarge, limit)
	}
	return nil
}

func newPushDoc(contentType string, data []byte, rev string) pushDoc {
	data = bytes.Clone(data)
	if rev == "" {
		sum := sha256.Sum256(data)
		rev = hex.EncodeToString(sum[:8])
	}
	return pushDoc{contentType: contentType, data: data, rev: rev}
}
