// Migrations upgrade _meta.schemaVersion through an explicit chain before decode.
// See docs/design/spec.md#reload-pipeline.

package transform

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Migration upgrades a merged configuration map from From to To.
type Migration struct {
	From  int
	To    int
	Apply func(m map[string]any) error
}

// Chain is an ordered, validated set of Migrations that can be applied in sequence. Use NewChain(...)
// to construct one.
type Chain struct {
	target int
	byFrom map[int]Migration
}

// NewChain builds a Chain ensuring every migration's From == previous.To (gap- and dup-free). target is
// the highest schemaVersion the chain can reach; clients should set it to the latest version their
// typed struct understands.
func NewChain(target int, migrations ...Migration) (*Chain, error) {
	sorted := slices.Clone(migrations)
	slices.SortStableFunc(sorted, func(a, b Migration) int { return cmp.Compare(a.From, b.From) })
	byFrom := make(map[int]Migration, len(sorted))
	for i, m := range sorted {
		if m.Apply == nil {
			return nil, fmt.Errorf("migration: nil Apply at index %d", i)
		}
		if m.From >= m.To {
			return nil, fmt.Errorf("migration: From=%d must be < To=%d", m.From, m.To)
		}
		if _, dup := byFrom[m.From]; dup {
			return nil, fmt.Errorf("migration: duplicate From=%d", m.From)
		}
		if i > 0 && m.From != sorted[i-1].To {
			return nil, fmt.Errorf("migration: gap between %d and %d", sorted[i-1].To, m.From)
		}
		byFrom[m.From] = m
	}
	if len(sorted) > 0 && sorted[len(sorted)-1].To != target {
		return nil, fmt.Errorf("migration: chain ends at %d, want target %d", sorted[len(sorted)-1].To, target)
	}
	return &Chain{target: target, byFrom: byFrom}, nil
}

// MetaKey is the conventional path inside the merged map storing the current schema version:
// _meta.schemaVersion.
const MetaKey = "_meta"

// FieldKey is the field inside MetaKey holding an int.
const FieldKey = "schemaVersion"

// CurrentVersion reads m._meta.schemaVersion. Missing values, and values that are not an integer
// representable as int, are treated as version 0 (assume the oldest schema). Integers arrive as
// json.Number from JSON, int from YAML, int64 from TOML and decimal strings from INI/env.
func CurrentVersion(m map[string]any) int {
	meta, _ := m[MetaKey].(map[string]any)
	if meta == nil {
		return 0
	}
	var n int64
	raw := meta[FieldKey]
	if v, ok := raw.(float32); ok {
		raw = float64(v)
	}
	switch v := raw.(type) {
	case int:
		return v
	case int8:
		n = int64(v)
	case int16:
		n = int64(v)
	case int32:
		n = int64(v)
	case int64:
		n = v
	case uint:
		if uint64(v) > math.MaxInt64 {
			return 0
		}
		n = int64(v)
	case uint8:
		n = int64(v)
	case uint16:
		n = int64(v)
	case uint32:
		n = int64(v)
	case uint64:
		if v > math.MaxInt64 {
			return 0
		}
		n = int64(v)
	case float64:
		if v != math.Trunc(v) || v < math.MinInt64 || v >= math.MaxInt64 {
			return 0
		}
		n = int64(v)
	case json.Number:
		i, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			return 0
		}
		n = i
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0
		}
		n = i
	default:
		return 0
	}
	if n < math.MinInt || n > math.MaxInt {
		return 0
	}
	return int(n)
}

// SetVersion writes m._meta.schemaVersion = v, creating _meta if absent.
func SetVersion(m map[string]any, v int) {
	meta, ok := m[MetaKey].(map[string]any)
	if !ok {
		meta = map[string]any{}
		m[MetaKey] = meta
	}
	meta[FieldKey] = v
}

// Run upgrades m to c.target, returning the final version. It is a no-op when m is already at or
// above target. Returns an error if the chain has a gap or any Apply fails (m may be partially
// mutated; the caller should discard m and roll back on error).
func (c *Chain) Run(m map[string]any) (int, error) {
	if c == nil {
		return 0, errors.New("migration: nil chain")
	}
	cur := CurrentVersion(m)
	if cur >= c.target {
		return cur, nil
	}
	for cur < c.target {
		mig, ok := c.byFrom[cur]
		if !ok {
			return cur, fmt.Errorf("migration: no migration from version %d", cur)
		}
		if err := mig.Apply(m); err != nil {
			return cur, fmt.Errorf("migration: %d->%d: %w", mig.From, mig.To, err)
		}
		cur = mig.To
	}
	SetVersion(m, cur)
	return cur, nil
}

// Target returns the highest version the chain can reach.
func (c *Chain) Target() int { return c.target }
