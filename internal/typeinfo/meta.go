package typeinfo

import "reflect"

// Meta describes generation metadata shared by Schema, YAML and env examples.
type Meta struct {
	Desc             string
	Default          string
	HasDefault       bool
	Required, Secret bool
	Min, Max         *float64
	OneOf            []string
}

// FieldMeta reads the desc tag (falling back to the fc desc= token), the
// default tag and fc constraints.
func FieldMeta(f reflect.StructField) Meta {
	parsed, _ := ParseFCTag(f.Tag.Get(TagKey))
	meta := Meta{
		Desc:     parsed.Desc,
		Required: parsed.Required,
		Secret:   parsed.Secret,
		Min:      parsed.Min,
		Max:      parsed.Max,
		OneOf:    parsed.OneOf,
	}
	if desc, ok := f.Tag.Lookup("desc"); ok {
		meta.Desc = desc
	}
	meta.Default, meta.HasDefault = f.Tag.Lookup(DefaultTagKey)
	return meta
}
