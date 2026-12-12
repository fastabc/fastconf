package source

import (
	"fmt"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
)

// Files use literal extensions; only an explicit content-type hint may contain MIME parameters.
func byExtension(ext string) (contracts.Decoder, bool) {
	return codec.Lookup(codec.LookupExt(ext))
}

// Preserve empty layers even when the path has no registered extension.
func snapshotFrom(name string, data []byte, hint, rev string, err error, lookup func(string) (contracts.Decoder, bool)) (contracts.Snapshot, error) {
	if err != nil {
		return contracts.Snapshot{}, err
	}
	if len(data) == 0 {
		return contracts.Snapshot{Map: map[string]any{}, Revision: rev, Owned: true}, nil
	}
	c, ok := lookup(hint)
	if !ok {
		return contracts.Snapshot{}, fmt.Errorf("source %q: %w: content-type %q", name, codec.ErrUnknownCodec, hint)
	}
	m, err := c.Decode(data)
	if err != nil {
		return contracts.Snapshot{}, err
	}
	// Decoder does not promise ownership; Owned snapshots must not alias its cache.
	return contracts.Snapshot{Map: confmap.DeepClone(m), Revision: rev, Owned: true}, nil
}
