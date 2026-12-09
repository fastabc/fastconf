package typeinfo

import (
	"reflect"
	"testing"
)

func TestFieldMeta_Precedence(t *testing.T) {
	type C struct {
		X int `desc:"new" default:"3" fc:"desc=old,required,secret,min=1,max=5,oneof=1|3|5"`
	}
	meta := FieldMeta(reflect.TypeFor[C]().Field(0))
	if meta.Desc != "new" || meta.Default != "3" || !meta.HasDefault || !meta.Required || !meta.Secret || *meta.Min != 1 || *meta.Max != 5 || len(meta.OneOf) != 3 {
		t.Fatalf("%+v", meta)
	}
}

func TestFieldMeta_IgnoresRemovedFCDefault(t *testing.T) {
	type C struct {
		X int `fc:"default=2"`
	}
	if meta := FieldMeta(reflect.TypeFor[C]().Field(0)); meta.HasDefault || meta.Default != "" {
		t.Fatalf("removed fc default read as metadata: %+v", meta)
	}
}

type MetadataEmbedded struct {
	Port int `fc:"min=1"`
}

func TestMetadataNilParents(t *testing.T) {
	type embedded struct{ *MetadataEmbedded }
	type deep struct{ Parent **MetadataEmbedded }
	for _, value := range []any{&embedded{}, &deep{}, (*deep)(nil), map[string]any{}} {
		if got := CheckFieldMeta(value); len(got) != 0 {
			t.Fatal("absent parent was validated")
		}
	}
	d := deep{}
	p := &MetadataEmbedded{Port: -1}
	d.Parent = &p
	if got := CheckFieldMeta(&d); len(got) != 1 {
		t.Fatal("existing invalid child not validated")
	}
}
