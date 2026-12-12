package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/fastabc/fastconf/providers/support"
)

// ResolverPrefix identifies a Vault KV v2 field reference.
const ResolverPrefix = "ref+vault://"

// Resolver reads one KV v2 scalar per reference, sharing Provider's HTTP/auth options.
type Resolver struct{ provider *Provider }

// NewResolver validates options without issuing requests. The application owns credentials.
func NewResolver(addr, token string, opts ...Option) (*Resolver, error) {
	p, err := New(addr, "-", token, opts...)
	if err != nil {
		return nil, err
	}
	return &Resolver{provider: p}, nil
}

// Resolve reads body in the form path#key. Error messages exclude reference
// material and response values. Dynamic credentials re-login once after 403.
func (r *Resolver) Resolve(ctx context.Context, body string) (string, error) {
	path, key, ok := strings.Cut(body, "#")
	if !ok || path == "" || key == "" {
		return "", errors.New("fastconf/vault: resolver: missing #key")
	}
	path = strings.Trim(path, "/")
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("fastconf/vault: resolver: invalid path")
		}
	}
	data, _, err := r.provider.readDataAt(ctx, path)
	if err != nil {
		return "", support.SafeError("fastconf/vault: resolver: read failed", err)
	}
	value, ok := data[key]
	if !ok {
		return "", errors.New("fastconf/vault: resolver: key not found")
	}
	switch v := value.(type) {
	case string:
		return v, nil
	case bool, json.Number:
		return fmt.Sprint(v), nil
	default:
		return "", errors.New("fastconf/vault: resolver: value is not a scalar")
	}
}
