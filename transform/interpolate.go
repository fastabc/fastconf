package transform

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/fastabc/fastconf/confmap"
)

// InterpolateOptions controls environment lookup and dotted configuration references.
type InterpolateOptions struct {
	Lookup func(name string) (string, bool)
	Refs   bool
}

const defaultExpansionLimit = 16 << 20

var errRequired = errors.New("transform: required variable unset or empty")

var interpolatePattern = regexp.MustCompile(`\$\$\{|\$\{([A-Za-z_][A-Za-z0-9_.]*)(?::([-?]?)([^}]*))?\}`)

// Env expands process environment variables (${VAR}, ${VAR:-default},
// ${VAR:?msg}, $${ escape) without enabling cross-field references.
func Env() Func { return Interpolate(InterpolateOptions{}) }

// Interpolate expands environment variables and, optionally, dotted scalar
// references. Lookup results are literal and never expanded a second time.
// Each call to the returned transform permits up to 16 MiB of expansion.
func Interpolate(opts InterpolateOptions) Func {
	return InterpolateWithLimit(opts, 0)
}

// InterpolateWithLimit is Interpolate with a per-call budget in bytes. Zero
// selects the 16 MiB default. A negative limit fails before any lookup.
// Each substitution, including those made while resolving references, consumes
// only the bytes by which its result exceeds the token's length. Shorter results
// do not replenish the budget. On error the input tree is left unchanged.
func InterpolateWithLimit(opts InterpolateOptions, maxGrowthBytes int) Func {
	if maxGrowthBytes == 0 {
		maxGrowthBytes = defaultExpansionLimit
	}
	if opts.Lookup == nil {
		opts.Lookup = os.LookupEnv
	}
	return func(root map[string]any) error {
		if maxGrowthBytes < 0 {
			return errors.New("interpolate: expansion limit must not be negative")
		}
		r := interpolation{opts: opts, root: root, limit: maxGrowthBytes, remaining: maxGrowthBytes}
		// Resolve against the original tree until every value succeeds. Otherwise
		// a reference could expand an already substituted environment value.
		changes, err := r.walk(root, 0)
		if err != nil {
			slices.Reverse(r.errorPath)
			return fmt.Errorf("interpolate %s: %w", strings.Join(r.errorPath, "."), err)
		}
		if changes != nil {
			maps.Copy(root, changes.(map[string]any))
		}
		return nil
	}
}

type interpolation struct {
	opts             InterpolateOptions
	root             map[string]any
	memo             map[string]string
	stack            []string
	errorPath        []string
	limit, remaining int
}

func (r *interpolation) reference(path string) (string, bool, error) {
	if value, ok := r.memo[path]; ok {
		return value, true, nil
	}
	if slices.Contains(r.stack, path) {
		return "", false, fmt.Errorf("cycle: %s", strings.Join(append(r.stack, path), " -> "))
	}
	if len(r.stack) >= 32 {
		return "", false, fmt.Errorf("maximum reference depth 32 exceeded")
	}
	value, ok := confmap.GetDotted(r.root, path)
	if !ok {
		return "", false, nil
	}
	switch v := value.(type) {
	case string:
		r.stack = append(r.stack, path)
		out, err := r.expand(v)
		r.stack = r.stack[:len(r.stack)-1]
		if err != nil {
			return "", false, fmt.Errorf("interpolate %s: %w", path, err)
		}
		if r.memo == nil {
			r.memo = make(map[string]string)
		}
		r.memo[path] = out
		return out, true, nil
	case json.Number:
		return v.String(), true, nil
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprint(v), true, nil
	default:
		return "", false, fmt.Errorf("reference %s is not a scalar", path)
	}
}

func (r *interpolation) expand(s string) (string, error) {
	if !strings.Contains(s, "${") {
		return s, nil
	}
	var out strings.Builder
	rest := s
	for {
		// Consume one match at a time: stop on the first error without
		// collecting offsets for every token in the input.
		m := interpolatePattern.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		value, err := r.replace(rest, m)
		if err != nil {
			return "", err
		}
		growth := len(value) - (m[1] - m[0])
		if growth > r.remaining {
			return "", fmt.Errorf("expanded output exceeds growth limit of %d bytes", r.limit)
		}
		r.remaining -= max(growth, 0)
		out.WriteString(rest[:m[0]])
		out.WriteString(value)
		rest = rest[m[1]:]
	}
	if len(rest) == len(s) {
		return s, nil
	}
	out.WriteString(rest)
	return out.String(), nil
}

func (r *interpolation) replace(s string, m []int) (string, error) {
	if m[2] < 0 { // Escaped opening delimiter.
		return "${", nil
	}
	name := s[m[2]:m[3]]
	var op, body string
	if m[4] >= 0 {
		op, body = s[m[4]:m[5]], s[m[6]:m[7]]
	}
	isRef := strings.Contains(name, ".")
	var value string
	var ok bool
	if isRef {
		if !r.opts.Refs {
			return s[m[0]:m[1]], nil
		}
		var err error
		value, ok, err = r.reference(name)
		if err != nil {
			return "", err
		}
	} else {
		value, ok = r.opts.Lookup(name)
	}
	if ok && value != "" {
		return value, nil
	}
	if op == "?" {
		if body == "" {
			body = "value is required"
		}
		return "", fmt.Errorf("%w: %s", errRequired, body)
	}
	if m[4] >= 0 {
		return body, nil
	}
	if isRef && !ok {
		return "", fmt.Errorf("reference %s not found", name)
	}
	return value, nil
}

// walk returns nil for an unchanged subtree. Clone changed containers only;
// the caller already owns the root, so stage just its changed entries.
// Build diagnostic paths only when unwinding an error.
func (r *interpolation) walk(node any, depth int) (any, error) {
	if depth > 256 {
		return nil, errors.New("maximum tree depth exceeded")
	}
	switch n := node.(type) {
	case string:
		value, err := r.expand(n)
		if err != nil {
			return nil, err
		}
		if value != n {
			return value, nil
		}
	case map[string]any:
		var out map[string]any
		for k, v := range n {
			change, err := r.walk(v, depth+1)
			if err != nil {
				r.errorPath = append(r.errorPath, k)
				return nil, err
			}
			if change == nil {
				continue
			}
			if out == nil {
				if depth == 0 {
					out = make(map[string]any)
				} else {
					out = maps.Clone(n)
				}
			}
			out[k] = change
		}
		if out != nil {
			return out, nil
		}
	case []any:
		var out []any
		for i, v := range n {
			change, err := r.walk(v, depth+1)
			if err != nil {
				r.errorPath = append(r.errorPath, strconv.Itoa(i))
				return nil, err
			}
			if change != nil {
				if out == nil {
					out = slices.Clone(n)
				}
				out[i] = change
			}
		}
		if out != nil {
			return out, nil
		}
	}
	return nil, nil
}
