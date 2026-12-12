// Package http loads remote documents and polls for changes. Accepted ETags enable conditional
// GETs; body hashes detect changes when no ETag is provided. The default client has a 10s timeout
// and rejects redirects to protect headers.
package http

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	nethttp "net/http"
	"sync"
	"time"

	registry "github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/providerhttp"
	"github.com/fastabc/fastconf/internal/providerwatch"
	"github.com/fastabc/fastconf/providers/support"
)

// Doer permits custom clients, authenticated transports and test doubles.
type Doer = interface {
	Do(*nethttp.Request) (*nethttp.Response, error)
}

// Provider polls an HTTP endpoint on a configurable interval and emits a change event whenever the
// response payload (or its ETag) differs from the last accepted one.
type Provider struct {
	name         string
	url          string
	priority     int
	codec        contracts.Decoder
	client       Doer
	interval     time.Duration
	headers      map[string]string
	maxBodyBytes int64
	onError      func(error)
	loadGate     support.LoadGate

	mu              sync.Mutex
	etag            string
	bodyHash        [32]byte
	loaded          bool
	lastBody        map[string]any
	contentType     string
	codecGeneration uint64
}

// Option mutates a Provider during construction. Use the With* helpers below to compose
// configuration without growing New's signature.
type Option func(*Provider)

// WithPriority overrides the default priority (PriorityKV).
func WithPriority(p int) Option { return func(pr *Provider) { pr.priority = p } }

// WithClient injects an alternate HTTP client (e.g. one with auth or instrumented for traces). The
// default has a 10s timeout and rejects redirects.
func WithClient(c Doer) Option { return func(pr *Provider) { pr.client = c } }

// WithInterval sets the poll interval (default: 30s); zero disables polling.
func WithInterval(d time.Duration) Option { return func(pr *Provider) { pr.interval = d } }

// WithMaxBodyBytes limits successful response bodies. Zero restores the 4 MiB default. The reader
// consumes one extra byte to reject truncation. New rejects negative limits.
func WithMaxBodyBytes(n int64) Option { return func(pr *Provider) { pr.maxBodyBytes = n } }

// WithHeader adds a static request header (Bearer tokens, tenant IDs, ...). Multiple calls
// accumulate.
func WithHeader(k, v string) Option {
	return func(pr *Provider) {
		if pr.headers == nil {
			pr.headers = map[string]string{}
		}
		pr.headers[k] = v
	}
}

// WithErrorHandler observes polling failures. Watch calls fn with the error
// when polls start failing and with nil on the first successful poll after
// that; repeated failures and errors caused by canceling the watch are not
// reported. fn runs on the polling goroutine and must not block or panic.
// Load errors still reach the caller, and reload errors reach Manager.Errors.
func WithErrorHandler(fn func(error)) Option { return func(pr *Provider) { pr.onError = fn } }

// New constructs an HTTP-backed Provider. name is surfaced as the "provider://<name>" source path,
// in reload reasons and in metrics labels; codec decodes the response body. A nil codec selects the
// registered codec by response Content-Type. Empty names and URLs return an error.
func New(name, url string, codec contracts.Decoder, opts ...Option) (*Provider, error) {
	if name == "" {
		return nil, errors.New("fastconf/http: provider name is required")
	}
	if url == "" {
		return nil, errors.New("fastconf/http: url is required")
	}
	p := &Provider{
		name:         name,
		url:          url,
		priority:     contracts.PriorityKV,
		codec:        codec,
		client:       providerhttp.HTTPClient(10 * time.Second),
		interval:     30 * time.Second,
		maxBodyBytes: contracts.DefaultMaxBodyBytes,
		loadGate:     support.NewLoadGate(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	if p.client == nil {
		return nil, errors.New("fastconf/http: client must not be nil")
	}
	if p.interval < 0 {
		return nil, errors.New("fastconf/http: interval must not be negative")
	}
	if p.maxBodyBytes < 0 {
		return nil, errors.New("fastconf/http: maxBodyBytes must not be negative")
	}
	return p, nil
}

// Name implements contracts.Provider.
func (p *Provider) Name() string { return p.name }

// Describe implements contracts.Describer.
func (p *Provider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: p.priority}
}

// Load fetches the URL and returns the decoded payload. It updates the provider's ETag / body-hash
// bookkeeping so the next Watch tick can short-circuit unchanged responses. A 304 response returns
// the previously-loaded snapshot rather than an error.
func (p *Provider) Load(ctx context.Context) (contracts.Snapshot, error) {
	// The read and its accepted revision must not race another Load.
	if err := p.loadGate.Acquire(ctx); err != nil {
		return contracts.Snapshot{}, err
	}
	defer p.loadGate.Release()
	generation := p.decoderGeneration()
	body, etag, contentType, notModified, err := p.fetch(ctx, generation)
	if err != nil {
		return contracts.Snapshot{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// Snapshots share nested values with the accepted document. A top-level
	// copy is enough: the manager deep-clones provider maps before merging.
	if notModified {
		if !p.loaded || generation != p.codecGeneration {
			return contracts.Snapshot{}, fmt.Errorf("fastconf/http: 304 without an accepted document")
		}
		return contracts.Snapshot{Map: maps.Clone(p.lastBody), Revision: p.etag}, nil
	}
	hash := sha256.Sum256(body)
	if p.matchesDocument(hash, contentType, generation) {
		p.etag = etag
		return contracts.Snapshot{Map: maps.Clone(p.lastBody), Revision: p.etag}, nil
	}
	decoder := p.codec
	if decoder == nil {
		var ok bool
		decoder, ok = registry.ByContentType(contentType)
		if !ok {
			return contracts.Snapshot{}, fmt.Errorf("fastconf/http: %w: unsupported content-type", registry.ErrUnknownCodec)
		}
	}
	out, derr := decoder.Decode(body)
	if derr != nil {
		return contracts.Snapshot{}, support.SafeError("fastconf/http: decode failed", derr)
	}
	p.etag = etag
	p.bodyHash = hash
	p.lastBody = out
	p.contentType = contentType
	p.codecGeneration = generation
	p.loaded = true
	return contracts.Snapshot{Map: maps.Clone(out), Revision: p.etag}, nil
}

// Watch ticks every interval (default 30s) and emits an event when the remote payload changes.
// Returning a closed channel on ctx cancel keeps the manager's watcher loop tidy.
func (p *Provider) Watch(ctx context.Context, from string) (<-chan contracts.Event, error) {
	if p.interval <= 0 {
		return nil, nil
	}
	out := make(chan contracts.Event, 1)
	go func() {
		defer close(out)
		publish := providerwatch.ColdPublisher(ctx, out, from)
		t := time.NewTicker(p.interval)
		defer t.Stop()
		reporter := providerwatch.PollReporter{Handler: p.onError}
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				changed, revision, err := p.poll(ctx)
				reporter.Report(ctx, err)
				if changed {
					publish(contracts.Event{
						Source:   p.name,
						Reason:   "http-poll-diff",
						Revision: revision,
						At:       time.Now(),
					})
				}
			}
		}
	}()
	return out, nil
}

// poll probes without accepting decoded state. It returns whether the response
// changed and that response's ETag, so Watch need not read the mutable cache.
func (p *Provider) poll(ctx context.Context) (bool, string, error) {
	generation := p.decoderGeneration()
	body, etag, contentType, notModified, err := p.fetch(ctx, generation)
	if err != nil {
		return false, "", err
	}
	if notModified {
		return false, "", nil
	}
	hash := sha256.Sum256(body)
	p.mu.Lock()
	defer p.mu.Unlock()
	if etag == p.etag && p.matchesDocument(hash, contentType, generation) {
		return false, "", nil
	}
	// Only a successful Load may advance the accepted body/hash/ETag.
	// Retain the signal until a reader accepts it, including after decode errors.
	return true, etag, nil
}

// An explicit decoder is independent of registry changes. Sample before the
// conditional request so a registration during decoding invalidates our result.
func (p *Provider) decoderGeneration() uint64 {
	if p.codec != nil {
		return 0
	}
	return registry.Generation()
}

// Called with p.mu held.
func (p *Provider) matchesDocument(hash [32]byte, contentType string, generation uint64) bool {
	return p.loaded && p.bodyHash == hash && p.codecGeneration == generation && (p.codec != nil || p.contentType == contentType)
}

func (p *Provider) fetch(ctx context.Context, generation uint64) (body []byte, etag, contentType string, notModified bool, err error) {
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, p.url, nil)
	if err != nil {
		return nil, "", "", false, support.SafeError("fastconf/http: request failed", err)
	}
	for k, v := range p.headers {
		req.Header.Set(k, v)
	}
	p.mu.Lock()
	if p.etag != "" && p.codecGeneration == generation {
		req.Header.Set("If-None-Match", p.etag)
	}
	p.mu.Unlock()
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, "", "", false, support.SafeError("fastconf/http: request failed", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == nethttp.StatusNotModified:
		return nil, resp.Header.Get("ETag"), "", true, nil
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		b, rerr := support.ReadAllMax(resp.Body, p.maxBodyBytes)
		if rerr != nil {
			return nil, "", "", false, support.SafeError("fastconf/http: read failed", rerr)
		}
		return b, resp.Header.Get("ETag"), resp.Header.Get("Content-Type"), false, nil
	default:
		providerhttp.DrainError(resp)
		return nil, "", "", false, fmt.Errorf("fastconf/http: unexpected status %d", resp.StatusCode)
	}
}
