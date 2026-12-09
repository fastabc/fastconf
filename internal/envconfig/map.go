// Package envconfig contains the shared tree assembly used by env and dotenv.
package envconfig

import (
	"strings"

	"github.com/fastabc/fastconf/confmap"
)

// GraftAt wraps inner below root, or returns inner when root is empty.
func GraftAt(inner map[string]any, root []string) map[string]any {
	if len(root) == 0 {
		return inner
	}
	out := map[string]any{}
	confmap.Set(out, root, inner)
	return out
}

// SetEnvValue writes a matching environment key to the path chosen by replacer.
func SetEnvValue(dst map[string]any, key, value, prefix string, replacer interface{ Replace(string) string }, coerce bool) {
	key, ok := strings.CutPrefix(key, prefix)
	if !ok || key == "" {
		return
	}
	if path := replacer.Replace(key); path != "" {
		confmap.SetDotted(dst, path, maybeCoerce(value, coerce))
	}
}

// maybeCoerce converts scalar strings only when enabled.
func maybeCoerce(s string, enabled bool) any {
	if !enabled {
		return s
	}
	return confmap.Coerce(s, confmap.CoerceOptions{IgnoreCase: true})
}
