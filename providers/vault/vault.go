// Package vault loads Vault KV v2 through its HTTP API. Flat keys expand using a configurable
// separator (default dot). X-Vault-Token authenticates requests; optional Auth supports re-login
// before expiry. Watch polls secret metadata for version changes and can also report token renewal
// events.
package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	nethttp "net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/providerhttp"
	"github.com/fastabc/fastconf/internal/providerwatch"
	"github.com/fastabc/fastconf/providers/support"
)

// Doer matches *nethttp.Client; injected for tests / instrumented transports / Vault Agent
// sidecars.
type Doer = interface {
	Do(*nethttp.Request) (*nethttp.Response, error)
}

// Provider implements contracts.Provider for KV v2 secrets.
type Provider struct {
	name         string
	addr         string
	mount        string
	path         string
	token        string
	priority     int
	separator    string
	interval     time.Duration
	maxBodyBytes int64
	client       Doer
	onError      func(error)
	loadGate     support.LoadGate

	// version is the last version Load read successfully. loadStarts numbers
	// Load calls; loadedThrough is the highest number that has finished. A
	// Watch session retries a notification once a Load started after it
	// finishes, so a failed read is retried and an older read is ignored.
	mu            sync.Mutex
	version       int
	loadStarts    uint64
	loadedThrough uint64

	// Pluggable auth + lease renewal: see Auth interface + renewer goroutine.
	auth        Auth
	renewBefore time.Duration
	tokenTTL    atomic.Int64 // nanoseconds
	loginGate   support.LoadGate
}

// Option mutates a Provider during construction.
type Option func(*Provider)

// WithName overrides the default Provider name.
func WithName(n string) Option { return func(p *Provider) { p.name = n } }

// WithPriority overrides the default priority (PriorityKV).
func WithPriority(priority int) Option { return func(p *Provider) { p.priority = priority } }

// WithMount overrides the KV v2 mount path (default "secret").
func WithMount(m string) Option {
	return func(p *Provider) { p.mount = strings.Trim(m, "/") }
}

// WithSeparator changes the key splitter used to reconstruct nested maps from flat KV string keys
// (default ".").
func WithSeparator(s string) Option { return func(p *Provider) { p.separator = s } }

// WithInterval sets the metadata-poll interval used by Watch (default 30s). Set to 0 to disable
// metadata polling. Auth renewal may still emit events unless WithRenewBefore(0) also disables it.
func WithInterval(d time.Duration) Option { return func(p *Provider) { p.interval = d } }

// WithMaxBodyBytes limits successful KV and metadata response bodies. Zero restores the 4 MiB
// default and rejects oversized documents before decode.
func WithMaxBodyBytes(n int64) Option { return func(p *Provider) { p.maxBodyBytes = n } }

// WithClient injects an alternate HTTP client. The caller must enforce redirect and credential
// isolation; the supplied client is never modified.
func WithClient(c Doer) Option { return func(p *Provider) { p.client = c } }

// WithErrorHandler observes metadata polling failures. Watch calls fn with the
// error when polls start failing and with nil on the first successful poll
// after that; repeated failures and errors caused by canceling the watch are
// not reported. Displayed errors omit response details; errors.Is / errors.As
// reach the cause. Auth renewal failures are not reported here. fn runs on the
// polling goroutine and must not block or panic.
func WithErrorHandler(fn func(error)) Option {
	return func(p *Provider) { p.onError = fn }
}

// New constructs a Vault KV v2 provider rooted at addr+mount+path. addr is a full URL such as
// "https://vault.example.com:8200"; path is the secret path under data/, e.g. "myapp/config".
func New(addr, path, token string, opts ...Option) (*Provider, error) {
	if addr == "" {
		return nil, errors.New("vault: addr is empty")
	}
	if path == "" {
		return nil, errors.New("vault: path is empty")
	}
	p := &Provider{
		addr:         strings.TrimRight(addr, "/"),
		mount:        "secret",
		path:         strings.Trim(path, "/"),
		token:        token,
		priority:     contracts.PriorityKV,
		separator:    ".",
		interval:     30 * time.Second,
		maxBodyBytes: contracts.DefaultMaxBodyBytes,
		loadGate:     support.NewLoadGate(),
		renewBefore:  30 * time.Second,
		client:       providerhttp.HTTPClient(10 * time.Second),
		loginGate:    support.NewLoadGate(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	if p.client == nil {
		return nil, errors.New("vault: client must not be nil")
	}
	if p.interval < 0 {
		return nil, errors.New("vault: interval must not be negative")
	}
	if p.maxBodyBytes < 0 {
		return nil, errors.New("vault: maxBodyBytes must not be negative")
	}
	if p.renewBefore < 0 {
		return nil, errors.New("vault: renewBefore must not be negative")
	}
	if p.token == "" && p.auth == nil {
		return nil, errors.New("vault: token is empty (use WithAuth for dynamic tokens)")
	}
	if p.name == "" {
		p.name = fmt.Sprintf("vault://%s/%s", p.mount, p.path)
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
	p.mu.Lock()
	p.loadStarts++
	seq := p.loadStarts
	p.mu.Unlock()

	data, version, err := p.readData(ctx)
	p.mu.Lock()
	if err == nil {
		p.version = version
	}
	p.loadedThrough = max(p.loadedThrough, seq)
	p.mu.Unlock()
	if err != nil {
		return contracts.Snapshot{}, support.SafeError("vault: load failed", err)
	}
	var rev string
	if version > 0 {
		rev = strconv.Itoa(version)
	}
	return contracts.Snapshot{Map: p.expand(data), Revision: rev, Owned: true}, nil
}

// Watch starts an independent polling/renewal session and closes its event channel after
// cancellation and all session publishers have stopped. It returns nil when both metadata polling
// and auth renewal are disabled.
func (p *Provider) Watch(ctx context.Context, from string) (<-chan contracts.Event, error) {
	if err := p.ensureToken(ctx); err != nil {
		return nil, err
	}
	if p.interval == 0 && (p.auth == nil || p.renewBefore <= 0) {
		return nil, nil
	}
	out := make(chan contracts.Event, 4)
	go func() {
		defer close(out)
		publish := providerwatch.ColdPublisher(ctx, out, from)
		var publishers sync.WaitGroup
		if p.auth != nil && p.renewBefore > 0 {
			publishers.Add(1)
			go func() {
				defer publishers.Done()
				p.renewLoop(ctx, publish)
			}()
		}
		if p.interval > 0 {
			p.watchLoop(ctx, publish)
		} else {
			<-ctx.Done()
		}
		publishers.Wait()
	}()
	return out, nil
}

func (p *Provider) watchLoop(ctx context.Context, publish func(contracts.Event) bool) {
	tick := time.NewTicker(p.interval)
	defer tick.Stop()
	reporter := providerwatch.PollReporter{Handler: p.onError}
	var notified int
	var notifiedAt uint64 // loadStarts when notified was sent
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		v, err := p.readMetadataVersion(ctx)
		if err != nil {
			err = support.SafeError("vault: metadata poll failed", err)
		}
		reporter.Report(ctx, err)
		if err != nil || v == 0 {
			continue
		}
		// Suppress repeats until a Load started after the notification
		// finishes. A new session has its own pending version, so
		// cancellation cannot strand a notification.
		p.mu.Lock()
		version, loadStarts, loadedThrough := p.version, p.loadStarts, p.loadedThrough
		p.mu.Unlock()
		if v == version || (v == notified && loadedThrough <= notifiedAt) {
			continue
		}
		// Retry on the next tick when the queue is full.
		if publish(contracts.Event{Source: p.name, Reason: "vault-version", Revision: strconv.Itoa(v), At: time.Now()}) {
			notified, notifiedAt = v, loadStarts
		}
	}
}

// kvData mirrors /v1/<mount>/data/<path> response shape.
type kvData struct {
	Data struct {
		Data     map[string]any `json:"data"`
		Metadata struct {
			Version int `json:"version"`
		} `json:"metadata"`
	} `json:"data"`
}

// loadToken returns the current Vault token under p.mu so concurrent renews in renewLoop /
// ensureToken cannot race the HTTP request path. Go strings are two words; an unprotected read can
// tear during rotation.
func (p *Provider) loadToken() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.token
}

func (p *Provider) invalidateToken() {
	p.mu.Lock()
	p.token = ""
	p.mu.Unlock()
}

func (p *Provider) readData(ctx context.Context) (map[string]any, int, error) {
	if err := p.ensureToken(ctx); err != nil {
		return nil, 0, err
	}
	data, ver, err := p.readDataAt(ctx, p.path)
	var status *dataStatusError
	if p.auth != nil && errors.As(err, &status) && status.code == nethttp.StatusForbidden {
		p.invalidateToken()
		if err := p.ensureToken(ctx); err != nil {
			return nil, 0, err
		}
		data, ver, err = p.readDataAt(ctx, p.path)
	}
	return data, ver, err
}

func (p *Provider) readDataAt(ctx context.Context, path string) (map[string]any, int, error) {
	url := fmt.Sprintf("%s/v1/%s/data/%s", p.addr, p.mount, path)
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-Vault-Token", p.loadToken())
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != nethttp.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, 0, &dataStatusError{code: resp.StatusCode, body: strings.TrimSpace(string(body))}
	}
	body, err := support.ReadAllMax(resp.Body, p.maxBodyBytes)
	if err != nil {
		return nil, 0, fmt.Errorf("vault: read body: %w", err)
	}
	var out kvData
	// Preserve integers and decimal literals before either typed decoding or
	// field resolution; float64 would silently round large secret values.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, 0, fmt.Errorf("vault: decode: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, 0, errors.New("vault: expected one JSON response")
	}
	return out.Data.Data, out.Data.Metadata.Version, nil
}

type kvMetadata struct {
	Data struct {
		CurrentVersion int `json:"current_version"`
	} `json:"data"`
}

func (p *Provider) readMetadataVersion(ctx context.Context) (int, error) {
	if err := p.ensureToken(ctx); err != nil {
		return 0, err
	}
	ver, code, err := p.readMetadataVersionOnce(ctx)
	if p.auth != nil && code == nethttp.StatusForbidden {
		p.invalidateToken()
		if err := p.ensureToken(ctx); err != nil {
			return 0, err
		}
		ver, _, err = p.readMetadataVersionOnce(ctx)
	}
	return ver, err
}

func (p *Provider) readMetadataVersionOnce(ctx context.Context) (int, int, error) {
	url := fmt.Sprintf("%s/v1/%s/metadata/%s", p.addr, p.mount, p.path)
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, url, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("X-Vault-Token", p.loadToken())
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != nethttp.StatusOK {
		return 0, resp.StatusCode, fmt.Errorf("vault metadata: status %d", resp.StatusCode)
	}
	body, err := support.ReadAllMax(resp.Body, p.maxBodyBytes)
	if err != nil {
		return 0, resp.StatusCode, fmt.Errorf("vault metadata: read body: %w", err)
	}
	var out kvMetadata
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, resp.StatusCode, err
	}
	return out.Data.CurrentVersion, resp.StatusCode, nil
}

// expand reconstructs nested maps from flat keys split on separator. "database.dsn" → {database:
// {dsn: …}}; collisions are resolved by preferring the deeper write (Vault keys are unique, so
// this only matters when an operator stores both "a" and "a.b"). Keys are processed in ascending
// segment-count order so deeper paths always win regardless of map-iteration order.
func (p *Provider) expand(in map[string]any) map[string]any {
	if p.separator == "" || len(in) == 0 {
		out := make(map[string]any, len(in))
		for k, v := range in {
			out[k] = v
		}
		return out
	}
	// Collect and sort keys by segment count (ascending) so that
	// shallow writes happen first and deeper writes reliably overwrite
	// them, producing deterministic output across reloads.
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ci := strings.Count(keys[i], p.separator)
		cj := strings.Count(keys[j], p.separator)
		if ci != cj {
			return ci < cj
		}
		return keys[i] < keys[j]
	})
	out := map[string]any{}
	for _, k := range keys {
		v := in[k]
		parts := strings.Split(k, p.separator)
		cur := out
		for i, seg := range parts {
			if i == len(parts)-1 {
				cur[seg] = v
				break
			}
			next, ok := cur[seg].(map[string]any)
			if !ok {
				next = map[string]any{}
				cur[seg] = next
			}
			cur = next
		}
	}
	return out
}

type dataStatusError struct {
	code int
	body string
}

func (e *dataStatusError) Error() string { return fmt.Sprintf("vault: status %d: %s", e.code, e.body) }
