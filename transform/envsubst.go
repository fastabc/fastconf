package transform

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// errRequired marks an unset ${VAR:?} reference.
var errRequired = errors.New("EnvSubst: required variable unset")

// envPattern matches ${VAR}, ${VAR:-default}, or ${VAR:?optional message}.
// Bare $VAR is intentionally NOT matched to avoid clashing with
// bcrypt-style password fields. Capture groups:
//
//  1. name
//  2. operator — "-" (default) or "?" (required); empty for bare ${VAR}
//  3. body    — default value or error message; empty when no operator
var envPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::([-?])([^}]*))?\}`)

// EnvSubst returns a transform that walks every string value in the tree and substitutes
// occurrences of ${VAR}, ${VAR:-default}, or ${VAR:?required message}. A ${VAR:?...} reference
// whose variable is unset or empty aborts the reload (fastconf.ErrTransform). EnvSubst is the
// canonical place for ${VAR} interpolation in fastconf; providers/env and
// providers/dotenv deliberately do not expand variables inside their values.
func EnvSubst() Func { return EnvSubstWith(os.Getenv) }

// EnvSubstWith substitutes variables using lookup instead of os.Getenv.
// Passing nil falls back to os.Getenv.
// See docs/cookbook/sources/env-replacer.md for environment and dotenv composition.
func EnvSubstWith(lookup func(string) string) Func {
	if lookup == nil {
		lookup = os.Getenv
	}
	return func(root map[string]any) error {
		var firstErr error
		walkStrings(root, func(s string) string {
			if !strings.Contains(s, "${") {
				return s
			}
			matches := envPattern.FindAllStringSubmatchIndex(s, -1)
			if len(matches) == 0 {
				return s
			}
			var b strings.Builder
			b.Grow(len(s))
			last := 0
			for _, idx := range matches {
				b.WriteString(s[last:idx[0]])
				name := s[idx[2]:idx[3]]
				var op, body string
				if idx[4] >= 0 {
					op = s[idx[4]:idx[5]]
				}
				if idx[6] >= 0 {
					body = s[idx[6]:idx[7]]
				}
				v := lookup(name)
				switch op {
				case "?":
					if v == "" && firstErr == nil {
						msg := body
						if msg == "" {
							msg = "variable is required"
						}
						firstErr = fmt.Errorf("%w: ${%s:?}: %s", errRequired, name, msg)
					}
					b.WriteString(v)
				case "-":
					if v != "" {
						b.WriteString(v)
					} else {
						b.WriteString(body)
					}
				default:
					b.WriteString(v)
				}
				last = idx[1]
			}
			b.WriteString(s[last:])
			return b.String()
		})
		return firstErr
	}
}

func walkStrings(node any, fn func(string) string) any {
	switch v := node.(type) {
	case map[string]any:
		for k, vv := range v {
			v[k] = walkStrings(vv, fn)
		}
		return v
	case []any:
		for i, vv := range v {
			v[i] = walkStrings(vv, fn)
		}
		return v
	case string:
		return fn(v)
	default:
		return v
	}
}
