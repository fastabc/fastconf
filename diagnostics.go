package fastconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/secret"
)

// DiffChange classifies one DiffEntry as an add, removal, or in-place
// modification of a dotted path between two State values.
type DiffChange uint8

const (
	// DiffAdded means the path exists in the right-hand map but not the left.
	DiffAdded DiffChange = iota
	// DiffRemoved means the path exists in the left-hand map but not the right.
	DiffRemoved
	// DiffModified means the path exists in both with non-equal scalar values.
	DiffModified
)

// String reports the change kind.
func (c DiffChange) String() string {
	switch c {
	case DiffAdded:
		return "added"
	case DiffRemoved:
		return "removed"
	case DiffModified:
		return "modified"
	default:
		return fmt.Sprintf("DiffChange(%d)", uint8(c))
	}
}

// DiffEntry describes one diagnostic difference: Before is nil for DiffAdded,
// After is nil for DiffRemoved, and both are populated for DiffModified.
type DiffEntry struct {
	Path   string
	Change DiffChange
	Before any
	After  any
}

type segmentedDiff struct {
	DiffEntry
	segs []string
}

// diffMaps returns sorted dotted-path differences between two generic
// maps, retaining path segments for unambiguous value lookup. Scalar
// equality uses JSON comparison so map ordering does not produce diffs.
func diffMaps(prefix []string, a, b map[string]any) []segmentedDiff {
	path := make([]string, len(prefix), len(prefix)+16)
	copy(path, prefix)
	return appendDiffs(nil, path, a, b)
}

func appendDiffs(out []segmentedDiff, prefix []string, a, b map[string]any) []segmentedDiff {
	ordered := make([]string, 0, len(a)+len(b))
	for k := range a {
		ordered = append(ordered, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			ordered = append(ordered, k)
		}
	}
	slices.Sort(ordered)
	for _, k := range ordered {
		path := append(prefix, k)
		va, oka := a[k]
		vb, okb := b[k]
		change := DiffModified
		switch {
		case oka && !okb:
			change = DiffRemoved
		case !oka && okb:
			change = DiffAdded
		default:
			ma, _ := va.(map[string]any)
			mb, _ := vb.(map[string]any)
			if ma != nil && mb != nil {
				out = appendDiffs(out, path, ma, mb)
				continue
			}
			if jsonEqual(va, vb) {
				continue
			}
		}
		out = append(out, segmentedDiff{DiffEntry: DiffEntry{Path: strings.Join(path, "."), Change: change, Before: va, After: vb}, segs: slices.Clone(path)})
	}
	return out
}

// jsonEqual avoids marshaling ordinary scalars. Mixed types and unusual
// encodings retain the original JSON comparison, including marshal failures.
func jsonEqual(a, b any) bool {
	switch a := a.(type) {
	case nil, json.Number:
		if a == b {
			return true
		}
	case bool:
		if b, ok := b.(bool); ok {
			return a == b
		}
	case string:
		if b, ok := b.(string); ok && utf8.ValidString(a) && utf8.ValidString(b) {
			return a == b
		}
	}
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}

// FormatDiff renders human-readable lines. Rendering is outside the SemVer
// contract; consume DiffEntry fields for stable machine output.
func FormatDiff(entries []DiffEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		switch e.Change {
		case DiffAdded:
			out[i] = fmt.Sprintf("+ %s = %v", e.Path, e.After)
		case DiffRemoved:
			out[i] = fmt.Sprintf("- %s = %v", e.Path, e.Before)
		case DiffModified:
			out[i] = fmt.Sprintf("~ %s : %v -> %v", e.Path, e.Before, e.After)
		default:
			out[i] = fmt.Sprintf("? %s", e.Path)
		}
	}
	return out
}

// diagnosticDiff detects changes before redaction, then substitutes safe views.
// Secret-only changes remain visible even when both displayed values are masked.
func diagnosticDiff[T any](before, after *State[T]) ([]DiffEntry, error) {
	a, err := before.cachedJSONTree()
	if err != nil {
		return nil, fmt.Errorf("%w: diff previous snapshot: %w", fcerr.ErrDecode, err)
	}
	b, err := after.cachedJSONTree()
	if err != nil {
		return nil, fmt.Errorf("%w: diff next snapshot: %w", fcerr.ErrDecode, err)
	}
	entries := diffMaps(nil, a, b)
	if len(entries) == 0 {
		return nil, nil
	}
	beforeRedactor := before.displayRedactor()
	afterRedactor := after.displayRedactor()
	var beforePlan, afterPlan *secret.Plan
	if before != nil && before.value != nil {
		beforePlan = before.secretPlan()
	}
	if after != nil && after.value != nil {
		afterPlan = after.secretPlan()
	}
	out := make([]DiffEntry, len(entries))
	for i, e := range entries {
		out[i] = e.DiffEntry
		if e.Before != nil {
			if beforePlan != nil {
				out[i].Before = beforePlan.RedactPath(e.segs, e.Before, beforeRedactor)
			} else {
				out[i].Before = confmap.CloneValue(e.Before)
			}
		}
		if e.After != nil {
			if afterPlan != nil {
				out[i].After = afterPlan.RedactPath(e.segs, e.After, afterRedactor)
			} else {
				out[i].After = confmap.CloneValue(e.After)
			}
		}
	}
	return out, nil
}
