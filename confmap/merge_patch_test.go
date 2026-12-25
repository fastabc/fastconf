package confmap

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func decodeMergePatchFixture(t *testing.T, raw string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return m
}

// TestMergePatchRFC7396Vectors covers the RFC 7396 Appendix A examples whose
// patch is an object. Vectors with array, scalar or null patches replace the
// whole document and are outside the map-level API.
func TestMergePatchRFC7396Vectors(t *testing.T) {
	cases := []struct {
		name, target, patch, want string
	}{
		{"replace scalar", `{"a":"b"}`, `{"a":"c"}`, `{"a":"c"}`},
		{"add key", `{"a":"b"}`, `{"b":"c"}`, `{"a":"b","b":"c"}`},
		{"delete only key", `{"a":"b"}`, `{"a":null}`, `{}`},
		{"delete one key", `{"a":"b","b":"c"}`, `{"a":null}`, `{"b":"c"}`},
		{"scalar replaces array", `{"a":["b"]}`, `{"a":"c"}`, `{"a":"c"}`},
		{"array replaces scalar", `{"a":"c"}`, `{"a":["b"]}`, `{"a":["b"]}`},
		{"nested merge and delete", `{"a":{"b":"c"}}`, `{"a":{"b":"d","c":null}}`, `{"a":{"b":"d"}}`},
		{"array replaced wholesale", `{"a":[{"b":"c"}]}`, `{"a":[1]}`, `{"a":[1]}`},
		{"target null kept", `{"e":null}`, `{"a":1}`, `{"e":null,"a":1}`},
		{"non-object target", `{"x":[1,2]}`, `{"x":{"a":"b","c":null}}`, `{"x":{"a":"b"}}`},
		{"nested nulls dropped", `{}`, `{"a":{"bb":{"ccc":null}}}`, `{"a":{"bb":{}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MergePatch(decodeMergePatchFixture(t, tc.target), decodeMergePatchFixture(t, tc.patch))
			want := decodeMergePatchFixture(t, tc.want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("MergePatch = %#v, want %#v", got, want)
			}
		})
	}
}

func TestMergePatchDoesNotAliasInputs(t *testing.T) {
	target := map[string]any{"db": map[string]any{"host": "a", "port": 1}, "keep": []any{"x"}}
	patch := map[string]any{"db": map[string]any{"port": nil, "tags": []any{"t"}}, "new": map[string]any{"k": "v"}}

	got := MergePatch(target, patch)

	wantTarget := map[string]any{"db": map[string]any{"host": "a", "port": 1}, "keep": []any{"x"}}
	if !reflect.DeepEqual(target, wantTarget) {
		t.Fatalf("target mutated: %#v", target)
	}
	patch["db"].(map[string]any)["tags"].([]any)[0] = "changed"
	patch["new"].(map[string]any)["k"] = "changed"
	got["keep"].([]any)[0] = "changed"

	want := map[string]any{
		"db":   map[string]any{"host": "a", "tags": []any{"t"}},
		"keep": []any{"changed"},
		"new":  map[string]any{"k": "v"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %#v, want %#v", got, want)
	}
	if target["keep"].([]any)[0] != "x" {
		t.Fatalf("result aliases target: %#v", target)
	}
}

func TestMergePatchInPlace(t *testing.T) {
	t.Run("mutates owned target", func(t *testing.T) {
		target := map[string]any{"a": "b", "c": "d"}
		got := MergePatchInPlace(target, map[string]any{"a": nil})
		if _, ok := target["a"]; ok {
			t.Fatalf("target not modified in place: %#v", target)
		}
		if !reflect.DeepEqual(got, map[string]any{"c": "d"}) {
			t.Fatalf("got %#v", got)
		}
	})
	t.Run("nil target starts empty", func(t *testing.T) {
		got := MergePatchInPlace(nil, map[string]any{"a": nil, "b": 1})
		if !reflect.DeepEqual(got, map[string]any{"b": 1}) {
			t.Fatalf("got %#v", got)
		}
	})
}

func TestMergePatchGoNullContainers(t *testing.T) {
	// A patch built directly in Go must agree with its JSON wire form.
	patch := map[string]any{
		"nested": map[string]any{
			"nilMap": map[string]any(nil), "nilSlice": []any(nil),
			"emptyMap": map[string]any{}, "emptySlice": []any{},
			"array": []any{nil},
		},
	}
	wire, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	start := map[string]any{"nested": map[string]any{
		"nilMap": map[string]any{"old": "v"}, "nilSlice": "v",
		"emptyMap": map[string]any{"keep": true}, "emptySlice": []any{true},
	}}
	for _, op := range []struct {
		name  string
		apply func(map[string]any, map[string]any) map[string]any
	}{{"copy", MergePatch}, {"in_place", MergePatchInPlace}} {
		t.Run(op.name, func(t *testing.T) {
			want := op.apply(DeepClone(start), decodeMergePatchFixture(t, string(wire)))
			if got := op.apply(DeepClone(start), patch); !reflect.DeepEqual(got, want) {
				t.Fatalf("Go patch = %#v; wire-equivalent patch = %#v", got, want)
			}
		})
	}
}
