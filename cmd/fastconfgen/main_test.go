package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRenderSourceUnusualKeys(t *testing.T) {
	for _, key := range []string{"api/v1", "配置", "123name"} {
		t.Run(key, func(t *testing.T) {
			src, err := renderSource("config", "Config", map[string]any{key: "value"})
			if err != nil {
				t.Fatal(err)
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "config.go", src, 0)
			if err != nil {
				t.Fatal(err)
			}
			pkg, err := new(types.Config).Check("config", fset, []*ast.File{file}, nil)
			if err != nil {
				t.Fatal(err)
			}
			st := pkg.Scope().Lookup("Config").Type().Underlying().(*types.Struct)
			if st.NumFields() != 1 || !st.Field(0).Exported() {
				t.Fatalf("generated field is not exported: %s", src)
			}
			for _, name := range []string{"yaml", "json"} {
				if got := reflect.StructTag(st.Tag(0)).Get(name); got != key {
					t.Fatalf("%s tag = %q; want %q", name, got, key)
				}
			}
		})
	}
}

func TestRenderSourceRejectsUnsupportedTagKeys(t *testing.T) {
	for _, key := range []string{"", "-", "a`b", "a\"b", "a\\b", "a\nb"} {
		for _, value := range []any{
			map[string]any{key: "value"},
			[]any{map[string]any{key: "value"}},
		} {
			_, err := renderSource("config", "Config", map[string]any{"nested": value})
			if err == nil || !strings.Contains(err.Error(), "JSON struct tag") {
				t.Fatalf("key %q: error=%v; want an unsupported tag diagnostic", key, err)
			}
		}
	}
}

func TestExportName(t *testing.T) {
	cases := map[string]string{
		"foo":       "Foo",
		"foo_bar":   "FooBar",
		"foo-bar":   "FooBar",
		"http_port": "HTTPPort",
		"db.host":   "DBHost",
		"id":        "ID",
		"":          "Field",
	}
	for in, want := range cases {
		if got := exportName(in); got != want {
			t.Errorf("exportName(%q)=%q want %q", in, got, want)
		}
	}
}

func TestEmit_NestedStructAndSlice(t *testing.T) {
	m := map[string]any{
		"http_port": int64(8080),
		"db": map[string]any{
			"host": "localhost",
			"port": int64(5432),
		},
		"tags": []any{"a", "b"},
		"servers": []any{
			map[string]any{"name": "s1", "port": int64(1)},
		},
	}
	var b strings.Builder
	if err := emit(&b, "Config", m); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"type Config struct",
		"HTTPPort int64",
		"DB ConfigDB",
		"Tags []string",
		"Servers []ConfigServersItem",
		"type ConfigDB struct",
		"type ConfigServersItem struct",
		"Host string",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n---\n%s", want, out)
		}
	}
}

func TestEmit_DeduplicatesCollidingFieldNames(t *testing.T) {
	m := map[string]any{
		"foo-bar": int64(1),
		"foo_bar": int64(2),
	}
	var b strings.Builder
	if err := emit(&b, "Config", m); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"FooBar int64 `yaml:\"foo-bar\" json:\"foo-bar\"`",
		"FooBar2 int64 `yaml:\"foo_bar\" json:\"foo_bar\"`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n---\n%s", want, out)
		}
	}
}

func TestEmit_DeduplicatesNestedTypeNames(t *testing.T) {
	m := map[string]any{
		"a": map[string]any{
			"b": map[string]any{"x": int64(1)},
		},
		"a_b": map[string]any{"y": int64(2)},
	}
	var b strings.Builder
	if err := emit(&b, "Config", m); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"AB ConfigAB",
		"B ConfigAB2",
		"type ConfigAB struct",
		"type ConfigAB2 struct",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n---\n%s", want, out)
		}
	}
}

func TestEmit_SliceSamplesMergeObjectFields(t *testing.T) {
	m := map[string]any{
		"servers": []any{
			map[string]any{"name": "api"},
			map[string]any{"port": int64(8080), "tls": true},
		},
	}
	var b strings.Builder
	if err := emit(&b, "Config", m); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"Servers []ConfigServersItem",
		"Name string",
		"Port int64",
		"TLS bool",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n---\n%s", want, out)
		}
	}
}

func TestEmit_SliceSamplesKeepConflictingFieldsAsAny(t *testing.T) {
	m := map[string]any{
		"items": []any{
			map[string]any{"value": "one"},
			map[string]any{"value": int64(2)},
			map[string]any{"value": "three"},
		},
	}
	var b strings.Builder
	if err := emit(&b, "Config", m); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "Value any") {
		t.Fatalf("conflicting field should be any:\n%s", out)
	}
}

func TestRenderSourceFormatsGo(t *testing.T) {
	src, err := renderSource("config", "Config", map[string]any{
		"http_port": int64(8080),
	})
	if err != nil {
		t.Fatal(err)
	}
	out := string(src)
	if !strings.Contains(out, "package config") {
		t.Fatalf("missing package declaration:\n%s", out)
	}
	if !strings.Contains(out, "\tHTTPPort int64") {
		t.Fatalf("generated source is not gofmt-formatted:\n%s", out)
	}
}

func TestUniqueName_SuffixCollisions(t *testing.T) {
	used := map[string]int{}
	var got []string
	for _, base := range []string{"AB", "AB", "AB2", "AB2", "AB"} {
		got = append(got, uniqueName(base, used))
	}
	want := []string{"AB", "AB2", "AB22", "AB23", "AB3"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// The generated source must compile: format.Source alone does not catch duplicate fields/types.
func TestRenderSource_CompilesWithSuffixCollisions(t *testing.T) {
	if testing.Short() {
		t.Skip("invokes the go toolchain")
	}
	src, err := renderSource("config", "Config", map[string]any{
		"a-b":  int64(1),
		"a_b":  int64(2),
		"a_b2": int64(3),
		"x":    map[string]any{"k": int64(1)},
		"x-":   map[string]any{"k": int64(2)},
		"x2":   map[string]any{"k": int64(3)},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/gen\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "vet", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated source does not compile: %v\n%s\n---\n%s", err, out, src)
	}
}

func TestRenderSourceRejectsBlankPackage(t *testing.T) {
	if src, err := renderSource("_", "Config", nil); err == nil {
		t.Fatalf("generated invalid blank package name: %s", src)
	}
}

func TestRepeatedUnsignedSampleFieldsRetainUint64(t *testing.T) {
	items := []any{map[string]any{"id": uint64(1) << 63}, map[string]any{"id": ^uint64(0)}}
	src, err := renderSource("config", "Config", map[string]any{"items": items})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "ID uint64") {
		t.Fatalf("unsigned ID type lost while merging adjacent samples:\n%s", src)
	}
}
