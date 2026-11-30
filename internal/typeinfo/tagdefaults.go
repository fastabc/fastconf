package typeinfo

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// DefaultTagKey declares a literal default used only when an input key is absent.
const DefaultTagKey = "default"

// TagDefault is an immutable path plan for one absent-key default.
type fieldFoldIndex struct {
	exact  map[string]struct{}
	folded map[string]string // strings.ToLower(name) -> winning canonical JSON field name
}

func buildFieldFoldIndex(fields []JSONField) *fieldFoldIndex {
	exact := make(map[string]struct{}, len(fields))
	folded := make(map[string]string, len(fields))
	winIdx := make(map[string][]int, len(fields))
	for i := range fields {
		f := &fields[i]
		exact[f.Name] = struct{}{}
		low := strings.ToLower(f.Name)
		if prev, ok := winIdx[low]; !ok || slices.Compare(f.Field.Index, prev) < 0 {
			folded[low] = f.Name
			winIdx[low] = f.Field.Index
		}
	}
	return &fieldFoldIndex{exact: exact, folded: folded}
}

type TagDefault struct {
	Path       string
	Keys       []string
	Optional   []bool
	Raw        string
	foldNames  bool
	foldIndex  []*fieldFoldIndex
}

// TagDefaultsFor validates declarations and selects paths using the decode bridge's fields.
// It also rejects the removed fc:"default=…" token on any decoded field,
// including collection elements, so old declarations fail at construction.
func TagDefaultsFor(t reflect.Type, yamlBridge bool) ([]TagDefault, error) {
	var defs []TagDefault
	type visitKey struct {
		typ        reflect.Type
		collection bool
	}
	stack := map[visitKey]bool{}
	var visit func(reflect.Type, TagDefault, bool) error
	visit = func(t reflect.Type, parent TagDefault, collection bool) error {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		key := visitKey{t, collection}
		if stack[key] {
			return nil
		}
		stack[key] = true
		defer delete(stack, key)
		switch t.Kind() {
		case reflect.Slice, reflect.Array, reflect.Map:
			return visit(t.Elem(), parent, true)
		case reflect.Struct:
			var fields []JSONField
			if yamlBridge {
				StructFields(t, EmbedYAML, func(f reflect.StructField, index []int) {
					if f.Tag.Get("yaml") != "-" {
						f.Index = append([]int(nil), index...)
						name := stripTag(f.Tag.Get("yaml"))
						if name == "" {
							name = strings.ToLower(f.Name)
						}
						fields = append(fields, JSONField{Name: name, Field: f})
					}
				})
			} else {
				fields = JSONFields(t)
			}
			var idx *fieldFoldIndex
			if !yamlBridge {
				idx = buildFieldFoldIndex(fields)
			}
			for _, field := range fields {
				f, name := field.Field, field.Name
				optional := f.Type.Kind() == reflect.Pointer
				path := TagDefault{Keys: append(append([]string(nil), parent.Keys...), name), Optional: append(append([]bool(nil), parent.Optional...), optional)}
				if idx != nil {
					path.foldIndex = append(append([]*fieldFoldIndex(nil), parent.foldIndex...), idx)
				}
				path.Path = strings.Join(path.Keys, ".")
				path.foldNames = !yamlBridge
				raw, has := f.Tag.Lookup(DefaultTagKey)
				if has {
					if collection {
						return tagDefaultError(path.Path, "not supported inside collection elements")
					}
					ft := f.Type
					for ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if (ft.Kind() == reflect.Struct || ft.Kind() == reflect.Map) && !defaultUnmarshaler(f.Type) {
						return tagDefaultError(path.Path, "object defaults require a custom unmarshaler")
					}
					path.Raw = raw
					defs = append(defs, path)
				}
				if err := visit(f.Type, path, collection); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if t != nil {
		if err := CheckRemovedFCDefaults(t); err != nil {
			return nil, err
		}
		if err := visit(t, TagDefault{}, false); err != nil {
			return nil, err
		}
	}
	return defs, nil
}

// CheckRemovedFCDefaults checks declarations independently of rendering and field
// selection. A skipped field or an empty collection can still carry a legacy tag.
func CheckRemovedFCDefaults(t reflect.Type) error {
	var err error
	Reaches(t, func(typ reflect.Type) bool {
		if typ.Kind() != reflect.Struct {
			return false
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if (f.IsExported() || f.Anonymous) && HasRemovedFCDefault(f.Tag.Get(TagKey)) {
				name := FieldNamesOf(f).Primary
				if name == "" {
					name = f.Name
				}
				err = tagDefaultError(name, ErrRemovedFCDefault)
				return true
			}
		}
		return false
	})
	return err
}

func tagDefaultError(path, reason string) error {
	return fmt.Errorf("default tag %s: %s", path, reason)
}

func defaultUnmarshaler(t reflect.Type) bool {
	for _, iface := range []reflect.Type{reflect.TypeFor[encoding.TextUnmarshaler](), reflect.TypeFor[json.Unmarshaler]()} {
		if t.Implements(iface) || reflect.PointerTo(t).Implements(iface) {
			return true
		}
	}
	return false
}

// InjectTagDefaults fills missing leaves. Optional object parents are created
// only during forced construction-time validation. Explicit nulls remain present.
func InjectTagDefaults(root map[string]any, defs []TagDefault, force bool, record func(path, raw string)) {
	for _, d := range defs {
		nodes := []map[string]any{root}
		for i, key := range d.Keys[:len(d.Keys)-1] {
			var values []any
			for _, node := range nodes {
				if !d.foldNames {
					if v, ok := node[key]; ok {
						values = append(values, v)
					}
					continue
				}
				// Fast path: collect matching aliases first without sorting the entire map.
				var matched []string
				for actual := range node {
					if actual == key || d.matchesFolded(i, actual) {
						matched = append(matched, actual)
					}
				}
				if len(matched) > 1 {
					slices.Sort(matched)
				}
				for _, actual := range matched {
					values = append(values, node[actual])
				}
			}
			node := nodes[len(nodes)-1]

			if len(values) == 0 {
				if d.Optional[i] && !force {
					nodes = nil
					break
				}
				child := map[string]any{}
				node[key] = child
				values = append(values, child)
			}
			nodes = nil
			for _, value := range values {
				if value == nil && d.Optional[i] {
					// A later null resets a pointer; prior objects no longer
					// contribute to the decoded field.
					nodes = nil
				} else if child, ok := value.(map[string]any); ok {
					nodes = append(nodes, child)
				}
			}
			if len(nodes) == 0 {
				break
			}
		}
		if len(nodes) == 0 || d.leafPresent(nodes) {
			continue
		}
		nodes[len(nodes)-1][d.Keys[len(d.Keys)-1]] = d.Raw
		if record != nil {
			record(d.Path, d.Raw)
		}
	}
}

// Parent aliases must be merged in decode order, but leaf presence is an
// existence check. An exact key (including a null value) settles it immediately.
func (d *TagDefault) leafPresent(nodes []map[string]any) bool {
	i := len(d.Keys) - 1
	for _, node := range nodes {
		if _, ok := node[d.Keys[i]]; ok {
			return true
		}
		if d.foldNames {
			for actual := range node {
				if d.matchesFolded(i, actual) {
					return true
				}
			}
		}
	}
	return false
}

func (d *TagDefault) matchesFolded(i int, actual string) bool {
	if !d.foldNames || i >= len(d.foldIndex) || d.foldIndex[i] == nil {
		return false
	}
	key := d.Keys[i]
	if !strings.EqualFold(actual, key) {
		return false
	}
	idx := d.foldIndex[i]
	if _, exact := idx.exact[actual]; exact {
		return actual == key
	}
	return idx.folded[strings.ToLower(actual)] == key
}
