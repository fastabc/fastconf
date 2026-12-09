// Package s3 loads and decodes S3 objects, inferring the codec from the key unless
// Config.Codec overrides it. Conditional GetObject reuses the cached map on 304.
// It has no Watcher; use integrations/notify/sns and periodic reloads.
//
// New borrows an application-owned SDK client, supporting workload identity or
// refreshing credentials. Manager secret resolvers handle configuration values,
// not SDK authentication. See docs/cookbook/sources/cloud.md.
package s3

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/support"
)

// Config holds S3 object selection settings. Bucket and Key are required.
type Config struct {
	Bucket    string // S3 bucket name (required)
	Key       string // Object key / path within bucket (required)
	VersionID string // Pin a specific object version; empty means "current"
	Codec     string // Codec name; auto-inferred from Key extension if empty
	Priority  int    // Provider priority; default: contracts.PriorityKV
}

// API is the minimal subset of the AWS S3 client needed by Provider.
// Tests substitute an in-memory implementation; production code uses
// *awss3.Client returned by aws-sdk-go-v2/service/s3.
type API interface {
	GetObject(ctx context.Context, in *awss3.GetObjectInput, opts ...func(*awss3.Options)) (*awss3.GetObjectOutput, error)
}

// Provider implements contracts.Provider without Watcher, caching ETags and decoded
// bodies. Pair with integrations/notify/sns and WithResync for change-driven reloads.
type Provider struct {
	name         string
	bucket       string
	key          string
	versionID    string
	priority     int
	codec        contracts.Decoder
	client       API
	maxBodyBytes int64
	loadGate     support.LoadGate

	etag     string
	lastBody map[string]any
	loaded   bool
}

// Option configures an S3 provider during construction.
type Option func(*Provider)

// WithMaxBodyBytes limits the object body accepted by Load. Non-positive values
// restore the 4 MiB default. Oversized bodies return contracts.ErrTooLarge.
func WithMaxBodyBytes(n int64) Option {
	return func(p *Provider) {
		p.maxBodyBytes = n
		if n <= 0 {
			p.maxBodyBytes = contracts.DefaultMaxBodyBytes
		}
	}
}

// New borrows an application-configured S3 client without changing it.
// Configure workload identity, refreshing credentials, endpoint, path style,
// transport limits and retries on the client before construction.
func New(cfg Config, client API, opts ...Option) (*Provider, error) {
	if client == nil {
		return nil, errors.New("fastconf/s3: client is required")
	}
	if cfg.Bucket == "" {
		return nil, errors.New("fastconf/s3: bucket is required")
	}
	if cfg.Key == "" {
		return nil, errors.New("fastconf/s3: key is required")
	}
	dec, err := codec.ForPath(cfg.Codec, cfg.Key)
	if err != nil {
		// Preserve the S3 constructor's diagnostic when no extension maps to a codec.
		if cfg.Codec == "" && codec.LookupExt(path.Ext(cfg.Key)) == "" {
			return nil, fmt.Errorf("fastconf/s3: cannot infer codec from key %q; set Config.Codec explicitly", cfg.Key)
		}
		return nil, fmt.Errorf("fastconf/s3: %w", err)
	}
	p := &Provider{
		name:         fmt.Sprintf("s3://%s/%s", cfg.Bucket, cfg.Key),
		bucket:       cfg.Bucket,
		key:          cfg.Key,
		versionID:    cfg.VersionID,
		priority:     cmp.Or(cfg.Priority, contracts.PriorityKV),
		codec:        dec,
		client:       client,
		maxBodyBytes: contracts.DefaultMaxBodyBytes,
		loadGate:     support.NewLoadGate(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p, nil
}

// Name implements contracts.Provider.
func (p *Provider) Name() string { return p.name }

// Describe implements contracts.Describer.
func (p *Provider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: p.priority}
}

// Load fetches the object and decodes the body. On subsequent calls it sends
// If-None-Match with the cached ETag; a 304 response short-circuits decode and
// returns a deep copy of the cached map. Concurrent loads are serialized while
// honoring caller context cancellation.
func (p *Provider) Load(ctx context.Context) (contracts.Snapshot, error) {
	if err := p.loadGate.Acquire(ctx); err != nil {
		return contracts.Snapshot{}, err
	}
	defer p.loadGate.Release()

	in := &awss3.GetObjectInput{
		Bucket: aws.String(p.bucket),
		Key:    aws.String(p.key),
	}
	if p.versionID != "" {
		in.VersionId = aws.String(p.versionID)
	}
	if p.loaded && p.etag != "" {
		in.IfNoneMatch = aws.String(p.etag)
	}

	out, err := p.client.GetObject(ctx, in)
	if err != nil {
		if in.IfNoneMatch != nil && isNotModified(err) {
			return contracts.Snapshot{Map: confmap.DeepClone(p.lastBody), Revision: p.etag, Owned: true}, nil
		}
		return contracts.Snapshot{}, support.SafeError("fastconf/s3: get "+p.name+" failed", err)
	}
	defer func() { _ = out.Body.Close() }()
	body, err := support.ReadAllMax(out.Body, p.maxBodyBytes)
	if err != nil {
		return contracts.Snapshot{}, support.SafeError("fastconf/s3: read "+p.name+" failed", err)
	}

	m, derr := p.codec.Decode(body)
	if derr != nil {
		return contracts.Snapshot{}, support.SafeError("fastconf/s3: decode "+p.name+" failed", derr)
	}

	p.etag = aws.ToString(out.ETag)
	p.lastBody = m
	p.loaded = true
	return contracts.Snapshot{Map: confmap.DeepClone(m), Revision: p.etag, Owned: true}, nil
}

// isNotModified recognizes conditional-GetObject 304 responses through the SDK's
// wrapped smithy HTTP response error.
func isNotModified(err error) bool {
	if err == nil {
		return false
	}
	var re *smithyhttp.ResponseError
	if errors.As(err, &re) {
		return re.HTTPStatusCode() == http.StatusNotModified
	}
	return false
}

var _ contracts.Provider = (*Provider)(nil)
var _ contracts.Describer = (*Provider)(nil)
