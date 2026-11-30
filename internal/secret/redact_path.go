package secret

import (
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/fastabc/fastconf/confmap"
)

// RedactPath clones and redacts only the value located at segs within a JSON
// tree, avoiding a full-tree DeepClone and full-tree traversal when inspecting
// sparse diff entries or single paths.
func (p *Plan) RedactPath(segs []string, val any, r Redactor) any {
	if p == nil || val == nil {
		return val
	}
	if r == nil {
		r = DefaultRedactor
	}
	dotted := strings.Join(segs, ".")
	if p.pathDirectlySecret(segs) {
		return r(dotted, confmap.CloneValue(val))
	}
	cloned := confmap.CloneValue(val)
	if sub := p.root.descend(segs); sub != nil {
		cloned = sub.redact(cloned, dotted, r)
	}
	if len(p.patterns.tree) > 0 {
		redactPatterns(cloned, segs, p.patterns.tree, r)
	}
	for _, exact := range p.exactPaths {
		if len(exact) > len(segs) && slices.Equal(exact[:len(segs)], segs) {
			redactExact(cloned, exact[len(segs):], dotted, r)
		}
	}
	return cloned
}

// AncestorSecret reports whether the given prefix path (e.g. a parent container)
// is itself marked secret by struct tags, WithSecretPaths patterns, or exact paths.
func (p *Plan) AncestorSecret(segs []string) bool {
	return p != nil && len(segs) > 0 && p.pathDirectlySecret(segs)
}

// pathDirectlySecret reports whether segs itself or any ancestor of segs is
// marked secret by struct tags, WithSecretPaths patterns, or resolved exact paths.
func (p *Plan) pathDirectlySecret(segs []string) bool {
	if p.root.ancestorMarked(segs) {
		return true
	}
	for _, pat := range p.patterns.tree {
		for n := 1; n <= len(segs); n++ {
			if matchSegments(pat, segs[:n]) {
				return true
			}
		}
	}
	for _, exact := range p.exactPaths {
		if len(exact) <= len(segs) && slices.Equal(exact, segs[:len(exact)]) {
			return true
		}
	}
	return false
}

func (p *typePlan) ancestorMarked(segs []string) bool {
	cur := p
	for _, seg := range segs {
		if cur == nil || !cur.secrets {
			return false
		}
		if cur.opaque {
			return true
		}
		switch cur.kind {
		case reflect.Struct:
			var next *typePlan
			for _, f := range cur.fields {
				if f.name == seg {
					if f.marked {
						return true
					}
					next = f.child
					break
				}
			}
			cur = next
		case reflect.Slice, reflect.Array:
			if _, err := strconv.Atoi(seg); err != nil {
				return false
			}
			cur = cur.elem
		case reflect.Map:
			cur = cur.elem
		default:
			return false
		}
	}
	return cur != nil && cur.secrets && cur.opaque
}

func (p *typePlan) descend(segs []string) *typePlan {
	cur := p
	for _, seg := range segs {
		if cur == nil || !cur.secrets || cur.opaque {
			return cur
		}
		switch cur.kind {
		case reflect.Struct:
			var next *typePlan
			for _, f := range cur.fields {
				if f.name == seg {
					next = f.child
					break
				}
			}
			cur = next
		case reflect.Slice, reflect.Array:
			if _, err := strconv.Atoi(seg); err != nil {
				return nil
			}
			cur = cur.elem
		case reflect.Map:
			cur = cur.elem
		default:
			return nil
		}
	}
	return cur
}
