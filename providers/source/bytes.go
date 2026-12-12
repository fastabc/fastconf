// Package source provides local-file, fs.FS and in-memory document providers. Use providers/http for
// remote documents.
package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
)

// Bytes implements contracts.Provider with copied document bytes. contentType accepts
// extensions, dotted extensions or MIME types; use for bootstrap or in-memory input.
type Bytes struct {
	name         string
	contentType  string
	data         []byte
	priority     int
	rev          string
	maxBodyBytes int64
}

// NewBytes copies data into a Bytes. The default priority is contracts.PriorityStatic,
// so env and CLI providers override it. Override via WithPriority.
func NewBytes(name, contentType string, data []byte) *Bytes {
	data = bytes.Clone(data)
	sum := sha256.Sum256(data)
	return &Bytes{
		name:         name,
		contentType:  contentType,
		data:         data,
		priority:     contracts.PriorityStatic,
		rev:          hex.EncodeToString(sum[:8]),
		maxBodyBytes: contracts.DefaultMaxBodyBytes,
	}
}

// WithPriority returns b with priority overridden.
func (b *Bytes) WithPriority(p int) *Bytes { b.priority = p; return b }

// WithMaxBodyBytes limits the in-memory document before it is decoded. Zero restores the 4 MiB
// default.
func (b *Bytes) WithMaxBodyBytes(n int64) *Bytes { b.maxBodyBytes = n; return b }

// Name implements contracts.Provider.
func (b *Bytes) Name() string { return b.name }

// Describe implements contracts.Describer.
func (b *Bytes) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: b.priority}
}

// Load implements contracts.Provider.
func (b *Bytes) Load(ctx context.Context) (contracts.Snapshot, error) {
	data, ct, rev, err := b.read(ctx)
	return snapshotFrom(b.name, data, ct, rev, err, codec.ByContentType)
}

// read returns a copy of the raw document, its content-type hint and revision.
func (b *Bytes) read(_ context.Context) ([]byte, string, string, error) {
	max := b.maxBodyBytes
	if max <= 0 {
		max = contracts.DefaultMaxBodyBytes
	}
	if int64(len(b.data)) > max {
		return nil, "", "", fmt.Errorf("bytes source: %w: limit=%d bytes", contracts.ErrTooLarge, max)
	}
	return bytes.Clone(b.data), b.contentType, b.rev, nil
}
