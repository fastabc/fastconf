// Package consul loads Consul KV through its HTTP API. Watch uses blocking queries with
// X-Consul-Index, backing off from 250ms to 30s on errors. ModeKV expands slash-delimited keys
// with string values; ModeBlob decodes a single document with the supplied Codec.
package consul

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	nethttp "net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/providerhttp"
	"github.com/fastabc/fastconf/internal/providerwatch"
	"github.com/fastabc/fastconf/providers/support"
)

// Mode selects how the values returned by Consul are interpreted.
type Mode int

const (
	// ModeKV treats every key under Prefix as a leaf and reconstructs
	// a nested map by splitting on "/". Empty trailing keys (folder
	// markers) are skipped.
	ModeKV Mode = iota
	// ModeBlob decodes the first non-empty document at the exact prefix key
	// or below its directory via the supplied Codec.
	ModeBlob
)

// Doer matches *nethttp.Client; injected for tests / instrumented transports.
type Doer = interface {
	Do(*nethttp.Request) (*nethttp.Response, error)
}

// Provider is a contracts.Provider backed by the Consul HTTP API.
type Provider struct {
	name         string
	addr         string
	prefix       string
	priority     int
	mode         Mode
	codec        contracts.Decoder
	token        string
	dc           string
	wait         time.Duration
	maxBodyBytes int64
	client       Doer
	onError      func(error)
	loadGate     support.LoadGate

	mu    sync.Mutex
	index uint64
}

// Option mutates a Provider during construction.
type Option func(*Provider)

// WithPriority overrides the default priority (PriorityKV).
func WithPriority(p int) Option { return func(pr *Provider) { pr.priority = p } }

// WithName overrides the default Provider.Name() (defaults to "consul://<addr>/<prefix>").
func WithName(n string) Option { return func(pr *Provider) { pr.name = n } }

// WithMode selects KV vs Blob decoding.
func WithMode(m Mode) Option { return func(pr *Provider) { pr.mode = m } }

// WithCodec installs a Codec for ModeBlob; ignored in ModeKV.
func WithCodec(c contracts.Decoder) Option { return func(pr *Provider) { pr.codec = c } }

// WithToken sets the X-Consul-Token header for ACL-protected agents.
func WithToken(t string) Option { return func(pr *Provider) { pr.token = t } }

// WithDatacenter sets the ?dc= query parameter.
func WithDatacenter(dc string) Option { return func(pr *Provider) { pr.dc = dc } }

// WithWait overrides the blocking-query wait window (default 5m). Consul caps wait at 10m
// server-side.
func WithWait(d time.Duration) Option { return func(pr *Provider) { pr.wait = d } }

// WithMaxBodyBytes limits the successful KV response body. Zero restores the 4 MiB default; an
// oversized response is rejected before JSON decoding. New rejects negative limits.
func WithMaxBodyBytes(n int64) Option { return func(pr *Provider) { pr.maxBodyBytes = n } }

// WithClient injects an alternate HTTP client. The caller must enforce redirect and credential
// isolation; the supplied client is never modified.
func WithClient(c Doer) Option { return func(pr *Provider) { pr.client = c } }

// WithErrorHandler observes blocking-query failures during Watch.
func WithErrorHandler(fn func(error)) Option { return func(pr *Provider) { pr.onError = fn } }

// New constructs a Consul KV provider rooted at addr+prefix. addr is a full URL such as
// "http://127.0.0.1:8500"; prefix is a slash-rooted path such as "/myapp/" (leading and trailing
// slashes are normalised).
func New(addr, prefix string, opts ...Option) (*Provider, error) {
	if addr == "" {
		return nil, errors.New("fastconf/consul: addr is empty")
	}
	if _, err := url.Parse(addr); err != nil {
		return nil, fmt.Errorf("fastconf/consul: invalid addr: %w", err)
	}
	prefix = strings.Trim(prefix, "/")
	p := &Provider{
		addr:         strings.TrimRight(addr, "/"),
		prefix:       prefix,
		priority:     contracts.PriorityKV,
		wait:         5 * time.Minute,
		maxBodyBytes: contracts.DefaultMaxBodyBytes,
		loadGate:     support.NewLoadGate(),
		// Blocking queries use caller cancellation, not a fixed client timeout.
		client: providerhttp.HTTPClient(0),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	if p.client == nil {
		return nil, errors.New("fastconf/consul: client must not be nil")
	}
	if p.wait < 0 {
		return nil, errors.New("fastconf/consul: wait must not be negative")
	}
	if p.maxBodyBytes < 0 {
		return nil, errors.New("fastconf/consul: maxBodyBytes must not be negative")
	}
	if p.maxBodyBytes == 0 {
		p.maxBodyBytes = contracts.DefaultMaxBodyBytes
	}
	if p.name == "" {
		host := strings.TrimPrefix(strings.TrimPrefix(p.addr, "https://"), "http://")
		if parsed, perr := url.Parse(p.addr); perr == nil && parsed.Host != "" {
			host = parsed.Host
		}
		p.name = fmt.Sprintf("consul://%s/%s", host, prefix)
	}
	if p.mode == ModeBlob && p.codec == nil {
		return nil, errors.New("fastconf/consul: ModeBlob requires WithCodec")
	}
	return p, nil
}

// Name implements contracts.Provider.
func (p *Provider) Name() string { return p.name }

// Describe implements contracts.Describer.
func (p *Provider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: p.priority}
}

// Load implements contracts.Provider.
func (p *Provider) Load(ctx context.Context) (contracts.Snapshot, error) {
	// The read and its accepted revision must not race another Load.
	if err := p.loadGate.Acquire(ctx); err != nil {
		return contracts.Snapshot{}, err
	}
	defer p.loadGate.Release()
	m, idx, err := p.loadMap(ctx)
	if err != nil {
		return contracts.Snapshot{}, support.SafeError("fastconf/consul: load failed", err)
	}
	var rev string
	if idx > 0 {
		rev = strconv.FormatUint(idx, 10)
	}
	return contracts.Snapshot{Map: m, Revision: rev, Owned: true}, nil
}

// A single recursive GET against the prefix (with a trailing slash in ModeKV)
// populates the entire subtree and updates the stored Consul index for subsequent blocking-query
// Watch calls.
func (p *Provider) loadMap(ctx context.Context) (map[string]any, uint64, error) {
	pairs, idx, err := p.fetch(ctx, 0)
	if err != nil {
		return nil, 0, err
	}
	m, err := p.decode(pairs)
	if err != nil {
		return nil, 0, err
	}
	p.mu.Lock()
	p.index = idx
	p.mu.Unlock()
	return m, idx, nil
}

// Watch implements contracts.Watcher with a blocking-query loop. Returning a closed channel is
// reserved for ctx-cancelled shutdown; the loop keeps running until ctx.Done().
func (p *Provider) Watch(ctx context.Context, from string) (<-chan contracts.Event, error) {
	out := make(chan contracts.Event, 1)
	initialCursor := parseIndex(from)
	go p.watchLoop(ctx, out, initialCursor)
	return out, nil
}

func (p *Provider) watchLoop(ctx context.Context, out chan<- contracts.Event, initialCursor uint64) {
	defer close(out)
	backoff := providerwatch.Backoff{Min: 250 * time.Millisecond, Max: 30 * time.Second}
	reporter := providerwatch.PollReporter{Handler: p.onError}
	cursor := initialCursor
	var loaded uint64
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		p.mu.Lock()
		idx := p.index
		p.mu.Unlock()
		// Only a new successful Load may advance a reset watch cursor.
		if idx != loaded {
			cursor = max(cursor, idx)
			loaded = idx
		}
		newIdx, err := p.watchIndex(ctx, cursor)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			reporter.Report(ctx, support.SafeError("fastconf/consul: watch failed", err))
			if !backoff.Wait(ctx, 0, 0) {
				return
			}
			continue
		}
		reporter.Report(ctx, nil)
		backoff.Reset()
		if newIdx == 0 {
			// Older Consul servers can return a zero X-Consul-Index. Keep
			// the next request in blocking-query mode instead of spinning
			// on a cold, non-blocking read.
			cursor = 1
			continue
		}
		if cursor > 0 && newIdx < cursor {
			// A server restart can move the index backwards. Reset the
			// wait cursor and let the next full read establish a baseline.
			cursor = 1
			continue
		}
		reason := "consul-index"
		p.mu.Lock()
		accepted := p.index
		p.mu.Unlock()
		if newIdx == cursor {
			if newIdx == accepted {
				continue
			}
			reason = "consul-index-retry"
		}
		cursor = newIdx
		select {
		case <-ctx.Done():
			return
		case out <- contracts.Event{Source: p.name, Reason: reason, Revision: strconv.FormatUint(newIdx, 10), At: time.Now()}:
		default:
			// Reload pipeline already busy; the next iteration will
			// retry until Load accepts the latest index.
		}
	}
}

// kvPair mirrors the JSON shape returned by /v1/kv?recurse.
type kvPair struct {
	Key         string `json:"Key"`
	Value       string `json:"Value"` // base64
	ModifyIndex uint64 `json:"ModifyIndex"`
}

func (p *Provider) doKVRequest(ctx context.Context, index uint64, keysOnly bool) (*nethttp.Response, error) {
	prefix := p.prefix
	if prefix != "" && p.mode == ModeKV {
		prefix += "/"
	}
	// Blob queries retain the exact key as well as child documents. decode
	// filters sibling prefixes in either mode, even if a server returns them.
	u := fmt.Sprintf("%s/v1/kv/%s?recurse=true", p.addr, providerhttp.EscapePath(prefix))
	if keysOnly {
		u += "&keys=true"
	}
	if index > 0 {
		u += fmt.Sprintf("&index=%d&wait=%s", index, p.wait.String())
	}
	if p.dc != "" {
		u += "&dc=" + url.QueryEscape(p.dc)
	}
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if p.token != "" {
		req.Header.Set("X-Consul-Token", p.token)
	}
	return p.client.Do(req)
}

func (p *Provider) fetch(ctx context.Context, index uint64) ([]kvPair, uint64, error) {
	resp, err := p.doKVRequest(ctx, index, false)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case nethttp.StatusOK:
	case nethttp.StatusNotFound:
		// Empty subtree — surface as no pairs but keep index advance.
		return nil, parseIndex(resp.Header.Get("X-Consul-Index")), nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, 0, fmt.Errorf("fastconf/consul: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	body, err := support.ReadAllMax(resp.Body, p.maxBodyBytes)
	if err != nil {
		return nil, 0, fmt.Errorf("fastconf/consul: read body: %w", err)
	}
	var pairs []kvPair
	if err := json.Unmarshal(body, &pairs); err != nil {
		return nil, 0, fmt.Errorf("fastconf/consul: decode: %w", err)
	}
	return pairs, parseIndex(resp.Header.Get("X-Consul-Index")), nil
}

// watchIndex issues a lightweight keys-only blocking query so Watch observes
// X-Consul-Index changes without downloading and JSON-decoding full KV payloads.
func (p *Provider) watchIndex(ctx context.Context, index uint64) (uint64, error) {
	resp, err := p.doKVRequest(ctx, index, true)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case nethttp.StatusOK, nethttp.StatusNotFound:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, p.maxBodyBytes))
		return parseIndex(resp.Header.Get("X-Consul-Index")), nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return 0, fmt.Errorf("fastconf/consul: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

func parseIndex(s string) uint64 {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func (p *Provider) decode(pairs []kvPair) (map[string]any, error) {
	if len(pairs) == 0 {
		return map[string]any{}, nil
	}
	if p.mode == ModeBlob {
		// Find the single non-folder pair with non-empty value.
		for _, kv := range pairs {
			if !p.matchesPrefix(kv.Key) {
				continue
			}
			if strings.HasSuffix(kv.Key, "/") || kv.Value == "" {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(kv.Value)
			if err != nil {
				return nil, fmt.Errorf("fastconf/consul: base64 %s: %w", kv.Key, err)
			}
			tree, err := p.codec.Decode(raw)
			if err != nil {
				return nil, err
			}
			return confmap.DeepClone(tree), nil
		}
		return map[string]any{}, nil
	}
	out := map[string]any{}
	for _, kv := range pairs {
		if !p.matchesPrefix(kv.Key) {
			continue
		}
		key := strings.TrimPrefix(kv.Key, p.prefix)
		key = strings.TrimPrefix(key, "/")
		if key == "" || strings.HasSuffix(key, "/") {
			continue
		}
		val, err := base64.StdEncoding.DecodeString(kv.Value)
		if err != nil {
			return nil, fmt.Errorf("fastconf/consul: base64 %s: %w", kv.Key, err)
		}
		confmap.Set(out, strings.Split(key, "/"), string(val))
	}
	return out, nil
}

func (p *Provider) matchesPrefix(key string) bool {
	return p.prefix == "" || key == p.prefix || strings.HasPrefix(key, p.prefix+"/")
}
