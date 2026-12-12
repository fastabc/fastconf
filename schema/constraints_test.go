package schema_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/schema"
)

// Exercise the public decoder on the same values produced by the generator.
func loadJSON[T any](in string) (*T, error) {
	files := fstest.MapFS{"app.json": {Data: []byte(in)}}
	return fastconf.LoadFile[T]("app.json", fastconf.WithFS(files))
}

func TestJSONSchema_DurationChoices(t *testing.T) {
	type withUnits struct {
		Timeout *time.Duration `json:"timeout" fc:"oneof=1s|2s"`
	}
	type nanos struct {
		Timeout time.Duration `json:"timeout" fc:"oneof=1000000000|2000000000"`
	}
	type mixed struct {
		Timeout time.Duration `json:"timeout" fc:"oneof=1s|1000000000|2s|0|-1s"`
	}
	t.Run("units", func(t *testing.T) { checkDurationChoices[withUnits](t, []string{"1s", "2s"}) })
	t.Run("nanoseconds", func(t *testing.T) { checkDurationChoices[nanos](t, []string{"1s", "2s"}) })
	t.Run("mixed", func(t *testing.T) { checkDurationChoices[mixed](t, []string{"1s", "2s", "0", "-1s"}) })
	if got, err := loadJSON[withUnits](`{"timeout":null}`); err != nil || got.Timeout != nil {
		t.Errorf("nil timeout: %+v, %v", got, err)
	}
	if got, err := loadJSON[withUnits](`{"timeout":"1000ms"}`); err != nil || got.Timeout == nil || *got.Timeout != time.Second {
		t.Errorf("equivalent duration: %+v, %v", got, err)
	}
	type plain struct {
		Count int64 `json:"count" fc:"oneof=1s|2s"`
	}
	if _, err := loadJSON[plain](`{"count":1000000000}`); !errors.Is(err, fastconf.ErrInvalid) {
		t.Errorf("ordinary int64 took duration path: %v", err)
	}
}

func checkDurationChoices[T any](t *testing.T, want []string) {
	t.Helper()
	b, err := schema.JSONSchema(reflect.TypeFor[T]())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties map[string]struct{ Enum []string }
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	got := doc.Properties["timeout"].Enum
	if !slices.Equal(got, want) {
		t.Errorf("enum = %q, want %q", got, want)
	}
	for _, v := range got {
		if _, err := loadJSON[T](fmt.Sprintf(`{"timeout":%q}`, v)); err != nil {
			t.Errorf("generated %q: %v", v, err)
		}
	}
	if _, err := loadJSON[T](`{"timeout":"3s"}`); !errors.Is(err, fastconf.ErrInvalid) {
		t.Errorf("unexpected rejection error: %v", err)
	}
}

func TestJSONSchema_RejectsNoncanonicalChoices(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[struct {
			Choice bool `json:"item" fc:"oneof=yes|no"`
		}](),
		reflect.TypeFor[struct {
			Choice int `json:"item" fc:"oneof=01|02"`
		}](),
		reflect.TypeFor[struct {
			Choice uint64 `json:"item" fc:"oneof=01"`
		}](),
		reflect.TypeFor[struct {
			Choice time.Duration `json:"item" fc:"oneof=bad"`
		}](),
	} {
		if _, err := schema.JSONSchema(typ); err == nil || !strings.Contains(err.Error(), "item oneof") {
			t.Errorf("%v: %v; want field-specific oneof error", typ, err)
		}
	}
}

func TestJSONSchema_AccurateBounds(t *testing.T) {
	type offsets struct {
		Low   int64  `json:"low" fc:"min=9007199254740993"`
		High  int64  `json:"high" fc:"max=-9007199254740993"`
		Limit uint64 `json:"limit" fc:"min=18446744073709551615,max=18446744073709551615"`
	}
	type unusual struct {
		Positive int64   `json:"positive" fc:"min=+09007199254740993"`
		Negative int64   `json:"negative" fc:"max=-9.007199254740993e15"`
		Count    int     `json:"count" fc:"min=.5,max=0x1.8p+1"`
		Ratio    float64 `json:"ratio" fc:"min=0,max=1.5"`
	}
	for _, tc := range []struct {
		typ  reflect.Type
		want map[string][2]string
	}{
		{reflect.TypeFor[offsets](), map[string][2]string{
			"low":   {"9007199254740993", ""},
			"high":  {"", "-9007199254740993"},
			"limit": {"18446744073709551615", "18446744073709551615"},
		}},
		{reflect.TypeFor[unusual](), map[string][2]string{
			"positive": {"9007199254740993", ""},
			"negative": {"", "-9.007199254740993e15"},
			"count":    {"0.5", "3"},
			"ratio":    {"0", "1.5"},
		}},
	} {
		b, err := schema.JSONSchema(tc.typ)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Properties map[string]struct{ Minimum, Maximum json.RawMessage }
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		for key, want := range tc.want {
			prop := doc.Properties[key]
			if got := [2]string{string(prop.Minimum), string(prop.Maximum)}; got != want {
				t.Errorf("%s bounds = %v, want %v", key, got, want)
			}
		}
	}
	const valid = `{"low":9007199254740993,"high":-9007199254740993,"limit":18446744073709551615}`
	if _, err := loadJSON[offsets](valid); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"low":9007199254740992,"high":-9007199254740993,"limit":18446744073709551615}`,
		`{"low":9007199254740993,"high":-9007199254740992,"limit":18446744073709551615}`,
		`{"low":9007199254740993,"high":-9007199254740993,"limit":18446744073709551614}`,
	} {
		if _, err := loadJSON[offsets](bad); !errors.Is(err, fastconf.ErrInvalid) {
			t.Errorf("%s: expected rejection, got %v", bad, err)
		}
	}
}

func TestJSONSchema_InvertedLargeBounds(t *testing.T) {
	type inverted struct {
		Count uint64 `json:"count" fc:"min=9007199254740993,max=9007199254740992"`
	}
	_, generateErr := schema.JSONSchema(reflect.TypeFor[inverted]())
	_, loadErr := loadJSON[inverted](`{"count":9007199254740992}`)
	for name, err := range map[string]error{"schema": generateErr, "load": loadErr} {
		if err == nil || !strings.Contains(err.Error(), "count") || !strings.Contains(err.Error(), "min (9007199254740993) exceeds max (9007199254740992)") {
			t.Errorf("%s: expected tag error with both bounds, got %v", name, err)
		}
	}
}

func TestGenerators_CollectionDefaults(t *testing.T) {
	type element struct {
		Port int `json:"port" default:"80"`
	}
	type list struct {
		Items []element `json:"items"`
	}
	type ignored struct {
		Items []element `json:"-"`
	}
	for _, tc := range []struct {
		typ     reflect.Type
		wantErr bool
	}{
		{reflect.TypeFor[list](), true},
		{reflect.TypeFor[struct {
			Items [1]*element `json:"items"`
		}](), true},
		{reflect.TypeFor[struct {
			Items map[string]*element `json:"items"`
		}](), true},
		{reflect.TypeFor[ignored](), false},
		{reflect.TypeFor[element](), false},
	} {
		for name, run := range map[string]func(reflect.Type) ([]byte, error){
			"JSONSchema":  schema.JSONSchema,
			"ExampleYAML": schema.ExampleYAML,
			"ExampleEnv":  func(typ reflect.Type) ([]byte, error) { return schema.ExampleEnv(typ, "APP_", "__") },
		} {
			_, err := run(tc.typ)
			if (err != nil) != tc.wantErr || (err != nil && !strings.Contains(err.Error(), "items.port")) {
				t.Errorf("%s(%v) want error=%v; got %v", name, tc.typ, tc.wantErr, err)
			}
		}
	}
	if _, err := loadJSON[list](`{"items":[{"port":0}]}`); err == nil || !strings.Contains(err.Error(), "items.port") {
		t.Errorf("LoadFile: want rejected collection default even with explicit input, got %v", err)
	}
}
