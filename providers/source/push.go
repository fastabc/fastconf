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
)

// Push implements contracts.Provider for documents pushed in memory by an
// external control plane. Apply validates a candidate through a synchronous
// reload and keeps it only when that reload succeeds; other reloads always see
// the last committed document.
type Push struct {
	name         string
	priority     int
	maxBodyBytes int64

	applyMu   sync.Mutex // serializes Apply calls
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

// NewPush copies the initial document into a Push. contentType accepts the same
// hints as NewBytes; empty data is an empty layer. The default priority is
// contracts.PriorityKV, so env and CLI providers override pushed values.
func NewPush(name, contentType string, data []byte) *Push {
	return &Push{
		name:         name,
		priority:     contracts.PriorityKV,
		maxBodyBytes: contracts.DefaultMaxBodyBytes,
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
	doc, ok := ctx.Value(pushCandidateKey{p}).(pushDoc)
	if !ok {
		p.mu.RLock()
		doc = p.committed
		p.mu.RUnlock()
	}
	if err := p.checkSize(doc.data); err != nil {
		return contracts.Snapshot{}, err
	}
	return snapshotFrom(p.name, doc.data, doc.contentType, doc.rev, nil, codec.ByContentType)
}

// Apply stages a copy of data and calls reload with a context that makes Load
// return it. reload must run Manager.Reload with that context and pass onCommit
// through fastconf.WithOnCommit, which commits the candidate on the manager's
// writer goroutine only after the reload succeeds. Apply returns the reload
// error unchanged, leaving the committed document as it was. An empty rev uses
// a content hash.
//
// If ctx ends while the reload runs, the returned context error does not tell
// whether the candidate was committed. Do not call Apply from Manager
// subscribers, observers or WithOnCommit callbacks.
func (p *Push) Apply(ctx context.Context, contentType string, data []byte, rev string,
	reload func(ctx context.Context, onCommit func()) error) error {
	if reload == nil {
		return fmt.Errorf("push source %q: nil reload function", p.name)
	}
	if err := p.checkSize(data); err != nil {
		return err
	}
	p.applyMu.Lock()
	defer p.applyMu.Unlock()

	cand := newPushDoc(contentType, data, rev)
	var committed atomic.Bool
	onCommit := func() {
		p.mu.Lock()
		p.committed = cand
		p.mu.Unlock()
		committed.Store(true)
	}
	if err := reload(context.WithValue(ctx, pushCandidateKey{p}, cand), onCommit); err != nil {
		return err
	}
	if !committed.Load() {
		return fmt.Errorf("push source %q: %w", p.name, errNotCommitted)
	}
	return nil
}

var errNotCommitted = errors.New("reload succeeded without calling onCommit; pass it to fastconf.WithOnCommit")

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
