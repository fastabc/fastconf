// Package transform provides post-merge, pre-decode map transformations. Functions run in
// registration order; errors abort publication. Dotted paths address maps, not slice indices; use
// RFC 6902 patches for indexed edits. Defaults belong in struct tags or Defaulter, and labels in
// providers/labels.
package transform

import "github.com/fastabc/fastconf/confmap"

// Func mutates the merged configuration tree; returning an error aborts the reload. It is the
// function type fastconf.WithTransform accepts. Funcs run serially within one reload.
type Func = func(root map[string]any) error

// Aliases returns a transform that rewrites old keys to their new home. If the target path already
// has a value the new world wins and the alias is dropped.
func Aliases(mapping map[string]string) Func {
	return func(root map[string]any) error {
		for from, to := range mapping {
			v, ok := confmap.GetDotted(root, from)
			if !ok {
				continue
			}
			if _, exists := confmap.GetDotted(root, to); !exists {
				confmap.SetDotted(root, to, v)
			}
			confmap.DeleteDotted(root, from)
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


