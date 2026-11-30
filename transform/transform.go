// Package transform provides post-merge, pre-decode map transformations. Functions run in
// registration order; errors abort publication. Dotted paths address maps, not slice indices; use
// RFC 6902 patches for indexed edits. Defaults belong in struct tags or Defaulter, and labels in
// providers/labels.
package transform

import (
	"maps"
	"slices"

	"github.com/fastabc/fastconf/confmap"
)

// Func mutates the merged configuration tree; returning an error aborts the reload. It is the
// function type fastconf.WithTransform accepts. Funcs run serially within one reload.
type Func = func(root map[string]any) error

// Aliases returns a transform that rewrites old keys to their new home. If the target path already
// has a value the new world wins and the alias is dropped. Keys are processed in deterministic
// lexicographic order and self-mappings (from == to) are ignored.
func Aliases(mapping map[string]string) Func {
	type rule struct{ from, to string }
	rules := make([]rule, 0, len(mapping))
	for _, from := range slices.Sorted(maps.Keys(mapping)) {
		to := mapping[from]
		if from == "" || to == "" || from == to {
			continue
		}
		rules = append(rules, rule{from: from, to: to})
	}
	return func(root map[string]any) error {
		if len(rules) == 0 || root == nil {
			return nil
		}
		pending := make(map[string]any, len(rules))
		for _, r := range rules {
			v, ok := confmap.GetDotted(root, r.from)
			if !ok {
				continue
			}
			if _, existsInRoot := confmap.GetDotted(root, r.to); !existsInRoot {
				if _, alreadyMapped := pending[r.to]; !alreadyMapped {
					pending[r.to] = v
				}
			}
		}
		for _, r := range rules {
			confmap.DeleteDotted(root, r.from)
		}
		for _, to := range slices.Sorted(maps.Keys(pending)) {
			confmap.SetDotted(root, to, pending[to])
		}
		return nil
	}
}

// DeletePaths returns a transform that removes the specified dotted-path keys from the tree.
// Missing paths are silently ignored.
func DeletePaths(paths ...string) Func {
	return func(root map[string]any) error {
		for _, p := range paths {
			confmap.DeleteDotted(root, p)
		}
		return nil
	}
}
