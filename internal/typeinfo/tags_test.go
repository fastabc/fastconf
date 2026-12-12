package typeinfo_test

import (
	"reflect"
	"testing"

	"github.com/fastabc/fastconf/internal/typeinfo"
)

func TestFieldMeta_Precedence(t *testing.T) {
	type C struct {
		X int `desc:"new" default:"3" fc:"desc=old,required,secret,min=1,max=5,oneof=1|3|5"`
	}
	meta := typeinfo.FieldMeta(reflect.TypeFor[C]().Field(0))
	if meta.Desc != "new" || meta.Default != "3" || !meta.HasDefault || !meta.Required || !meta.Secret || *meta.Min != 1 || *meta.Max != 5 || len(meta.OneOf) != 3 {
		t.Fatalf("%+v", meta)
	}
}

func TestFieldMeta_IgnoresRemovedFCDefault(t *testing.T) {
	type C struct {
		X int `fc:"default=2"`
	}
	if meta := typeinfo.FieldMeta(reflect.TypeFor[C]().Field(0)); meta.HasDefault || meta.Default != "" {
		t.Fatalf("removed fc default read as metadata: %+v", meta)
	}
}

func TestFieldNamesOf_PrimaryPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		tag         reflect.StructTag
		want        string
	}{
		{"FieldName_PrefersJSON", "F", `json:"x" yaml:"y"`, "x"},
		{"FieldName_FallsBackToYAML", "F", `yaml:"y"`, "y"},
		{"FieldName_DefaultsLower", "Foo", "", "foo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := reflect.StructField{Name: tc.field, Tag: tc.tag}
			if got := typeinfo.FieldNamesOf(f).Primary; got != tc.want {
				t.Fatalf("Primary=%q want=%q", got, tc.want)
			}
		})
	}
}

func TestFieldNamesOf_InputAliasOrder(t *testing.T) {
	type S struct {
		Foo string `json:"foo_json,omitempty" yaml:"foo_yaml"`
		Bar string
	}
	foo, _ := reflect.TypeOf(S{}).FieldByName("Foo")
	got := typeinfo.FieldNamesOf(foo)
	if got.Primary != "foo_json" {
		t.Fatalf("Primary = %q, want foo_json", got.Primary)
	}
	want := []string{"foo_json", "foo_yaml", "foo", "Foo"}
	if !reflect.DeepEqual(got.InputAliases, want) {
		t.Fatalf("InputAliases = %v, want %v", got.InputAliases, want)
	}

	bar, _ := reflect.TypeOf(S{}).FieldByName("Bar")
	got = typeinfo.FieldNamesOf(bar)
	if got.Primary != "bar" {
		t.Fatalf("Bar Primary = %q, want bar", got.Primary)
	}
	if !reflect.DeepEqual(got.InputAliases, []string{"bar", "Bar"}) {
		t.Fatalf("Bar InputAliases = %v, want [bar Bar]", got.InputAliases)
	}
}
