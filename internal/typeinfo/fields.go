package typeinfo

import (
	"reflect"
	"sort"
	"strings"
	"unicode"
)

// Embed selects embedding rules; values may be combined.
type Embed uint8

const (
	EmbedJSON Embed = 1 << iota // Untagged anonymous structs, including unexported embeds.
	EmbedYAML                   // Exported fields tagged yaml:",inline".
)

// YAMLInline reports whether the YAML tag options include inline.
func YAMLInline(tag string) bool {
	_, flags, _ := strings.Cut(tag, ",")
	for flag := range strings.SplitSeq(flags, ",") {
		if flag == "inline" {
			return true
		}
	}
	return false
}

// StructFields visits fields after pointer indirection, flattening selected struct embeds.
// EmbedJSON also admits unexported anonymous structs; other unexported fields are skipped.
// Callers resolve names and ignored tags. index is relative to t and must not be retained.
// Embedded cycles are cut.
func StructFields(t reflect.Type, embed Embed, fn func(reflect.StructField, []int)) {
	stack := map[reflect.Type]bool{}
	var visit func(reflect.Type, []int)
	visit = func(t reflect.Type, index []int) {
		if t == nil {
			return
		}
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || stack[t] {
			return
		}
		stack[t] = true
		defer delete(stack, t)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if !f.IsExported() && (embed&EmbedJSON == 0 || !f.Anonymous || ft.Kind() != reflect.Struct) {
				continue
			}
			next := append(index, i)
			jsonTag := f.Tag.Get("json")
			jsonEmbed := embed&EmbedJSON != 0 && f.Anonymous && jsonTag != "-" && !validJSONName(stripTag(jsonTag))
			yamlEmbed := embed&EmbedYAML != 0 && YAMLInline(f.Tag.Get("yaml"))
			if ft.Kind() == reflect.Struct && (jsonEmbed || yamlEmbed) {
				visit(ft, next)
			} else {
				fn(f, next)
			}
		}
	}
	visit(t, nil)
}

// Reaches tests t and types reachable through pointers, elements, map keys/values,
// and exported or embedded fields. Each type is tested once.
func Reaches(t reflect.Type, pred func(reflect.Type) bool) bool {
	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type) bool
	visit = func(t reflect.Type) bool {
		if t == nil || seen[t] {
			return false
		}
		seen[t] = true
		if pred(t) {
			return true
		}
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			return visit(t.Elem())
		case reflect.Map:
			return visit(t.Key()) || visit(t.Elem())
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				if (f.IsExported() || f.Anonymous) && visit(f.Type) {
					return true
				}
			}
		}
		return false
	}
	return visit(t)
}

const maxTypeDepth = 256

// Walk visits exported fields and anonymous structs depth-first, dereferencing pointers.
// Untagged embeds share the parent path. Parent fields are visited before their children
// so metadata can apply to the parent and returning false can skip its descendants.
// Collections are visited without descending into elements.
func Walk(t reflect.Type, visit func(path string, index []int, f reflect.StructField) bool) {
	walk(t, "", nil, visit, 0, map[reflect.Type]struct{}{})
}

func walk(t reflect.Type, prefix string, idx []int, visit func(string, []int, reflect.StructField) bool, depth int, stack map[reflect.Type]struct{}) {
	if t == nil || depth > maxTypeDepth {
		return
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	if _, ok := stack[t]; ok {
		return
	}
	stack[t] = struct{}{}
	defer delete(stack, t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if !f.IsExported() && (!f.Anonymous || ft.Kind() != reflect.Struct) {
			continue
		}
		name := FieldNamesOf(f).Primary
		path := name
		if prefix != "" && name != "" {
			path = prefix + "." + name
		}
		if name == "" {
			path = prefix
		}
		nextIdx := append(append([]int(nil), idx...), i)
		if !visit(path, nextIdx, f) {
			continue
		}
		if ft.Kind() == reflect.Struct {
			walk(ft, path, nextIdx, visit, depth+1, stack)
		}
	}
}

// JSONField describes a field selected by encoding/json's naming, embedding, depth and
// tagged-field dominance rules. Index is relative to the root type.
type JSONField struct {
	Name   string
	Field  reflect.StructField
	tagged bool
}

// JSONFields returns an independent description of the serialized fields. Input aliases (including
// YAML tags) deliberately do not affect JSON output.
func JSONFields(t reflect.Type) []JSONField {
	var candidates []JSONField
	StructFields(t, EmbedJSON, func(f reflect.StructField, index []int) {
		tag := f.Tag.Get("json")
		if tag == "-" {
			return
		}
		name := stripTag(tag)
		if !validJSONName(name) {
			name = ""
		}
		tagged := name != ""
		if name == "" {
			name = f.Name
		}
		f.Index = append([]int(nil), index...)
		candidates = append(candidates, JSONField{Name: name, Field: f, tagged: tagged})
	})

	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if len(a.Field.Index) != len(b.Field.Index) {
			return len(a.Field.Index) < len(b.Field.Index)
		}
		return a.tagged && !b.tagged
	})
	var out []JSONField
	for i := 0; i < len(candidates); {
		j := i + 1
		for j < len(candidates) && candidates[j].Name == candidates[i].Name {
			j++
		}
		a := candidates[i]
		if j == i+1 || len(a.Field.Index) != len(candidates[i+1].Field.Index) || a.tagged != candidates[i+1].tagged {
			out = append(out, a)
		}
		i = j
	}
	return out
}

// JSONFoldName indexes encoding/json's case-insensitive match (EqualFold).
// Simple lowercase misses e.g. σ and ς. Use the smallest rune in a fold
// cycle and keep ASCII keys lowercase, so typical input needs no allocation.
func JSONFoldName(name string) string {
	return strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII {
			for {
				next := unicode.SimpleFold(r)
				if next <= r {
					r = next
					break
				}
				r = next
			}
		}
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
}

// Match encoding/json's accepted tag names; invalid tags fall back to Name.
func validJSONName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", r) {
			return false
		}
	}
	return true
}
