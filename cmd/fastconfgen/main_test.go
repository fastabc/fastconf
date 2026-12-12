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
	"runtime/debug"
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

func TestDecodeSingleYAML_RejectsSecondDocument(t *testing.T) {
	for _, sep := range []string{"\n", "\r", "\r\n"} {
		for _, suffix := range []string{"---\nb: 2", "---\n---\nb: 2", "---\nb: ["} {
			in := strings.ReplaceAll("a: 1\n"+suffix, "\n", sep)
			if _, err := decodeSingleYAML([]byte(in)); err == nil {
				t.Fatalf("accepted trailing YAML in %q", in)
			}
		}
	}
	for _, in := range []string{"", "# comment", "---\n---"} {
		if root, err := decodeSingleYAML([]byte(in)); err != nil || len(root) != 0 {
			t.Fatalf("empty input %q = %v, %v", in, root, err)
		}
	}
	for _, in := range []string{"a: 1\n---\n# empty\n---", "{\"a\":1}"} {
		if root, err := decodeSingleYAML([]byte(in)); err != nil || root["a"] != 1 {
			t.Fatalf("decodeSingleYAML(%q) = %v, %v", in, root, err)
		}
	}
}

func TestNormalizeYAMLValue_RejectsCollidingKeys(t *testing.T) {
	if _, err := normalizeYAMLValue(map[any]any{1: "left", "1": 42}); err == nil {
		t.Fatal("accepted colliding sample keys")
	}
	// Different spellings avoid the decoder's own identical-key check.
	in := "rows:\n  - options:\n      0x10: left\n      \"16\": 42\n"
	if _, err := decodeSingleYAML([]byte(in)); err == nil || !strings.Contains(err.Error(), "after string conversion") {
		t.Fatalf("nested key collision = %v", err)
	}
	root, err := decodeSingleYAML([]byte("options: {0x10: keep, field: true}"))
	if err != nil || !reflect.DeepEqual(root["options"], map[string]any{"16": "keep", "field": true}) {
		t.Fatalf("mixed keys = %v, %v", root, err)
	}
}

func TestBuildVersion(t *testing.T) {
	if buildVersion(nil) != "dev" {
		t.Fatal("missing build information must report dev")
	}
	for _, tc := range []struct{ version, revision, modified, want string }{
		{"v1.2.3", "123", "true", "v1.2.3"},
		{"(devel)", "1234567890abcdef", "true", "dev-1234567890ab-dirty"},
		{"", "123", "false", "dev-123"},
		{"", "", "true", "dev"},
	} {
		info := &debug.BuildInfo{
			Main:     debug.Module{Version: tc.version},
			Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: tc.revision}, {Key: "vcs.modified", Value: tc.modified}},
		}
		if got := buildVersion(info); got != tc.want {
			t.Errorf("buildVersion(%+v) = %q, want %q", tc, got, tc.want)
		}
	}
}
