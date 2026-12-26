// Package confmap operates on JSON-shaped map[string]any trees: Kustomize-style deep merge, RFC
// 6902 patches, dotted-path access, cloning and coercion.
package confmap

import (
	"encoding/json"
	"fmt"
)

// Options controls deep-merge behavior.
type Options struct {
	// AppendSlices, when true, appends source slices onto destination
	// slices instead of replacing them. Rare and must be enabled
	// explicitly in _meta.
	AppendSlices bool
	// Strict, when true, errors on type mismatch. Otherwise the source
	// value silently overwrites the destination value.
	Strict bool
	// MergeKeys maps dotted list-of-object paths to identifying fields (e.g.
	// "spec.containers": "name"). Matching objects merge recursively rather than replace.
	// See docs/cookbook/processing/strategic-merge.md.
	MergeKeys map[string]string
}

// MergeInPlace merges src into dst in O(n), without a new top-level map. Nil dst errors
// unless src is empty. Maps recurse; slices append only with AppendSlices, or merge
// by registered MergeKeys. Other values replace, unless Strict rejects a type conflict.
// On error dst may already contain partial changes. Use a private candidate
// for atomic publication. Inserted subtrees can share storage with src.
func MergeInPlace(dst, src map[string]any, opt Options) error {
	if dst == nil && len(src) != 0 {
		return fmt.Errorf("merger: cannot merge into a nil destination")
	}
	return deepAt(dst, src, "", opt)
}

func deepAt(dst, src map[string]any, prefix string, opt Options) error {
	for k, sv := range src {
		dv, ok := dst[k]
		if !ok {
			dst[k] = sv
			continue
		}
		merged, err := mergeValue(prefix, k, dv, sv, opt)
		if err != nil {
			return err
		}
		dst[k] = merged
	}
	return nil
}

func mergeValue(prefix, field string, dv, sv any, opt Options) (any, error) {
	// A successful scalar overwrite never needs a dotted path, even in
	// strict mode. Construct it only for diagnostics, recursion or list lookup.
	path := func() string {
		if prefix == "" {
			return field
		}
		return prefix + "." + field
	}
	switch ds := dv.(type) {
	case map[string]any:
		ss, ok := sv.(map[string]any)
		if !ok {
			if opt.Strict {
				return nil, fmt.Errorf("merger: type mismatch at %q: have map, got %T", path(), sv)
			}
			return sv, nil
		}
		if ds == nil {
			return ss, nil
		}
		var child string
		if opt.Strict || len(opt.MergeKeys) != 0 {
			child = path()
		}
		if err := deepAt(ds, ss, child, opt); err != nil {
			return nil, err
		}
		return ds, nil
	case []any:
		ss, ok := sv.([]any)
		if !ok {
			if opt.Strict {
				return nil, fmt.Errorf("merger: type mismatch at %q: have slice, got %T", path(), sv)
			}
			return sv, nil
		}
		// Strategic merge: if this path is registered in MergeKeys,
		// align entries by the configured key field and merge in place
		// rather than append/replace.
		if len(opt.MergeKeys) != 0 {
			list := path()
			if key := opt.MergeKeys[list]; key != "" {
				return strategicMergeList(list, ds, ss, key, opt)
			}
		}
		if opt.AppendSlices {
			return append(ds, ss...), nil
		}
		return ss, nil
	default:
		if opt.Strict && !sameKind(dv, sv) {
			return nil, fmt.Errorf("merger: type mismatch at %q: %T vs %T", path(), dv, sv)
		}
		return sv, nil
	}
}

// strategicMergeList aligns dst (a) and src (b) by the value of each entry's mergeKey field.
// Existing entries with matching keys are merged in place; entries with new keys are appended.
// Non-map entries are passed through unchanged.
func strategicMergeList(path string, a, b []any, key string, opt Options) ([]any, error) {
	idx := map[string]int{}
	for i, e := range a {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		k, ok := stringKey(m[key])
		if !ok {
			continue
		}
		idx[k] = i
	}
	for _, e := range b {
		m, ok := e.(map[string]any)
		if !ok {
			a = append(a, e)
			continue
		}
		k, ok := stringKey(m[key])
		if !ok {
			a = append(a, e)
			continue
		}
		if i, present := idx[k]; present {
			existing, ok := a[i].(map[string]any)
			if !ok {
				if opt.Strict {
					return nil, fmt.Errorf("merger: type mismatch at %q[%s]: have %T, got map", path, k, a[i])
				}
				a[i] = m
				continue
			}
			if err := deepAt(existing, m, path+"[]", opt); err != nil {
				return nil, err
			}
		} else {
			a = append(a, m)
			idx[k] = len(a) - 1
		}
	}
	return a, nil
}

func stringKey(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, t != ""
	default:
		return "", false
	}
}

func sameKind(a, b any) bool {
	switch a.(type) {
	case nil:
		return b == nil
	case bool:
		_, ok := b.(bool)
		return ok
	case string:
		_, ok := b.(string)
		return ok
	default:
		return isNumber(a) && isNumber(b)
	}
}

// isNumber matches the canonical Go numeric kinds plus json.Number. Stringer types deliberately do
// NOT count — time.Time, *os.File and other Stringers must not be silently treated as numbers in
// strict merges. Callers that need lenient "looks-like-a-number" semantics should opt into Coerce
// instead.
func isNumber(v any) bool {
	switch v.(type) {
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64,
		json.Number:
		return true
	}
	return false
}
