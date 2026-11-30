package secret

import (
	"strconv"
	"strings"
)

// patternPlan keeps distinct rules for real tree segments and flattened
// provenance paths, where literal dots in map keys are ambiguous.
type patternPlan struct{ tree, provenance [][]string }

func collapseDoubleStars(in []string) []string {
	out := make([]string, 0, len(in))
	for _, seg := range in {
		if seg == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, seg)
	}
	return out
}

func compilePatterns(patterns []string) patternPlan {
	var out patternPlan
	for _, pattern := range patterns {
		segments := collapseDoubleStars(strings.Split(pattern, "."))
		out.tree = append(out.tree, segments)
		var conservative []string
		for _, segment := range segments {
			conservative = append(conservative, segment)
			if segment == "*" {
				conservative = append(conservative, "**")
			}
		}
		out.provenance = append(out.provenance, collapseDoubleStars(conservative))
	}
	return out
}

func (p patternPlan) matchesValue(value any, path string) bool {
	if len(p.provenance) == 0 {
		return false
	}
	segments := strings.Split(path, ".")
	for _, pattern := range p.provenance {
		for n := 1; n <= len(segments); n++ {
			if matchSegments(pattern, segments[:n]) {
				return true
			}
		}
	}
	hit := false
	redactPatterns(value, segments, p.provenance, func(_ string, v any) any { hit = true; return v })
	return hit
}

func redactPatterns(node any, path []string, patterns [][]string, redact Redactor) {
	if len(patterns) == 0 {
		return
	}
	visit := func(seg string, value any, set func(any)) {
		p := append(path, seg)
		for _, pat := range patterns {
			if matchSegments(pat, p) {
				set(redact(strings.Join(p, "."), value))
				return
			}
		}
		redactPatterns(value, p, patterns, redact)
	}
	switch n := node.(type) {
	case map[string]any:
		for k, v := range n {
			visit(k, v, func(r any) { n[k] = r })
		}
	case []any:
		for i, v := range n {
			visit(strconv.Itoa(i), v, func(r any) { n[i] = r })
		}
	}
}

func matchSegments(pat, path []string) bool {
	pi, si := 0, 0
	starPat, starPath := -1, -1
	for si < len(path) {
		if pi < len(pat) && pat[pi] == "**" {
			starPat = pi
			starPath = si
			pi++
			continue
		}
		if pi < len(pat) && (pat[pi] == "*" || pat[pi] == path[si]) {
			pi++
			si++
			continue
		}
		if starPat >= 0 {
			pi = starPat + 1
			starPath++
			si = starPath
			continue
		}
		return false
	}
	for pi < len(pat) && pat[pi] == "**" {
		pi++
	}
	return pi == len(pat)
}
