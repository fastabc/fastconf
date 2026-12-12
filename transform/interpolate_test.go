package transform

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestInterpolate_EnvDefaults(t *testing.T) {
	root := map[string]any{"dsn": "postgres://${DB_USER:admin}:${DB_PASS}@${DB_HOST:127.0.0.1}:5432/app"}
	env := map[string]string{"DB_USER": "", "DB_PASS": "pw"}
	err := Interpolate(InterpolateOptions{Lookup: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})(root)
	if err != nil || root["dsn"] != "postgres://admin:pw@127.0.0.1:5432/app" {
		t.Fatalf("%v %v", root, err)
	}
}
func TestInterpolate_Syntax(t *testing.T) {
	env := map[string]string{"A": "${B}", "B": "x"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	for _, tc := range []struct{ in, want string }{
		{"${X:-d}", "d"}, {"$${HOME}", "${HOME}"}, {"${A}", "${B}"}, {"${server.x}", "${server.x}"}, {"${X}", ""},
	} {
		m := map[string]any{"v": []any{tc.in}}
		if err := Interpolate(InterpolateOptions{Lookup: lookup})(m); err != nil {
			t.Fatal(err)
		}
		if got := m["v"].([]any)[0]; got != tc.want {
			t.Fatalf("%q: got %q want %q", tc.in, got, tc.want)
		}
	}
	m := map[string]any{"v": "${X:?need X}"}
	if err := Interpolate(InterpolateOptions{Lookup: lookup})(m); !errors.Is(err, errRequired) || !strings.Contains(err.Error(), "interpolate v:") || !strings.Contains(err.Error(), "need X") {
		t.Fatal(err)
	}
}
func TestInterpolate_CrossFieldRef(t *testing.T) {
	root := map[string]any{"server": map[string]any{"base_url": "https://${HOST:example.com}", "port": json.Number("8080")}, "oauth": map[string]any{"callback": "${server.base_url}/cb"}, "probe": "${server.port}", "fallback": "${absent.x:d}"}
	if err := Interpolate(InterpolateOptions{Lookup: func(string) (string, bool) { return "", false }, Refs: true})(root); err != nil {
		t.Fatal(err)
	}
	if root["oauth"].(map[string]any)["callback"] != "https://example.com/cb" || root["probe"] != "8080" || root["fallback"] != "d" {
		t.Fatal(root)
	}
}
func TestInterpolate_RefErrors(t *testing.T) {
	for _, tc := range []struct {
		root map[string]any
		want string
	}{
		{map[string]any{"v": "${a.b}"}, "not found"},
		{map[string]any{"a": map[string]any{"x": "${b.y}"}, "b": map[string]any{"y": "${a.x}"}}, "cycle"},
		{map[string]any{"v": "${server.tls}", "server": map[string]any{"tls": map[string]any{}}}, "not a scalar"},
	} {
		err := Interpolate(InterpolateOptions{Refs: true})(tc.root)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v", err)
		}
	}
}
func TestInterpolate_EnvValueNotReexpanded(t *testing.T) {
	for range 20 {
		root := map[string]any{"a": map[string]any{"x": "${A}"}, "b": "${a.x}"}
		lookup := func(k string) (string, bool) {
			if k == "A" {
				return "${B}", true
			}
			return "x", true
		}
		if err := Interpolate(InterpolateOptions{Refs: true, Lookup: lookup})(root); err != nil {
			t.Fatal(err)
		}
		if root["b"] != "${B}" {
			t.Fatal(root)
		}
	}
}

func TestInterpolate_ReusedAcrossRoots(t *testing.T) {
	expand := Interpolate(InterpolateOptions{Refs: true})
	for _, host := range []string{"first", "second"} {
		root := map[string]any{"server": map[string]any{"host": host}, "url": "https://${server.host}"}
		if err := expand(root); err != nil {
			t.Fatal(err)
		}
		if got := root["url"]; got != "https://"+host {
			t.Fatalf("url = %q for host %q", got, host)
		}
	}
}

func TestInterpolate_ErrorPreservesInput(t *testing.T) {
	items := []any{"$${HOST}", "${missing.field}"}
	root := map[string]any{"items": items}
	if err := Interpolate(InterpolateOptions{Refs: true})(root); err == nil || !strings.Contains(err.Error(), "interpolate items.1:") {
		t.Fatalf("expected an error at items.1, got %v", err)
	}
	want := []any{"$${HOST}", "${missing.field}"}
	if !slices.Equal(root["items"].([]any), want) || !slices.Equal(items, want) {
		t.Fatalf("failed interpolation changed the input: root = %v, items = %v", root, items)
	}
}

func TestInterpolate_BraceWithDefault(t *testing.T) {
	root := map[string]any{
		"db":   map[string]any{"dsn": "${DB_DSN:-postgres://localhost/x}"},
		"port": "${PORT}",
		"raw":  "$2b$10$abcdef",
		"list": []any{"${A:-x}", "static"},
	}
	tr := Interpolate(InterpolateOptions{Lookup: func(name string) (string, bool) {
		if name == "PORT" {
			return "9090", true
		}
		return "", false
	}})
	if err := tr(root); err != nil {
		t.Fatal(err)
	}
	if got := root["db"].(map[string]any)["dsn"]; got != "postgres://localhost/x" {
		t.Errorf("default substitution wrong: %v", got)
	}
	if got := root["port"]; got != "9090" {
		t.Errorf("env substitution wrong: %v", got)
	}
	if got := root["raw"]; got != "$2b$10$abcdef" {
		t.Errorf("bare $ should not be substituted: %v", got)
	}
	lst := root["list"].([]any)
	if lst[0] != "x" || lst[1] != "static" {
		t.Errorf("list walk wrong: %v", lst)
	}
}

func TestInterpolate_RequiredVariableMissing(t *testing.T) {
	root := map[string]any{
		"db": map[string]any{"dsn": "${DB_DSN:?database DSN is required}"},
	}
	tr := Interpolate(InterpolateOptions{Lookup: func(string) (string, bool) { return "", false }})
	err := tr(root)
	if err == nil {
		t.Fatal("expected error for missing required variable")
	}
	if !errors.Is(err, errRequired) {
		t.Fatalf("error must wrap the required-variable error: %v", err)
	}
	const want = "database DSN is required"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error must include user message %q: %v", want, err)
	}
}

func TestInterpolate_RequiredVariableEmpty(t *testing.T) {
	root := map[string]any{"x": "${X:?}"}
	tr := Interpolate(InterpolateOptions{Lookup: func(string) (string, bool) { return "", true }})
	err := tr(root)
	if err == nil {
		t.Fatal("expected error for required-but-empty variable")
	}
	if !errors.Is(err, errRequired) {
		t.Fatalf("error must wrap the required-variable error: %v", err)
	}
}

func TestInterpolate_RequiredVariablePresent(t *testing.T) {
	root := map[string]any{"x": "${X:?missing}"}
	tr := Interpolate(InterpolateOptions{Lookup: func(name string) (string, bool) {
		if name == "X" {
			return "set", true
		}
		return "", false
	}})
	if err := tr(root); err != nil {
		t.Fatalf("expected no error when variable is set: %v", err)
	}
	if got := root["x"]; got != "set" {
		t.Fatalf("got %v want set", got)
	}
}

func TestInterpolate_RequiredFirstErrorWins(t *testing.T) {
	// A single value gives a deterministic order without relying on map iteration.
	root := map[string]any{"v": "${A:?first} ${B:?second}"}
	err := Interpolate(InterpolateOptions{Lookup: func(string) (string, bool) { return "", false }})(root)
	if !errors.Is(err, errRequired) || !strings.Contains(err.Error(), "first") || strings.Contains(err.Error(), "second") {
		t.Fatalf("want only the first required-variable error, got %v", err)
	}
}

func TestEnvReadsCurrentLiteral(t *testing.T) {
	tr := Env()
	t.Setenv("FASTCONF_SECOND", "must-not-expand")
	for _, want := range []string{"one", "${FASTCONF_SECOND}"} {
		t.Setenv("FASTCONF_INPUT", want)
		root := map[string]any{"value": "${FASTCONF_INPUT}"}
		if err := tr(root); err != nil || root["value"] != want {
			t.Fatalf("got %v, err=%v; want %q", root["value"], err, want)
		}
	}
}

func TestInterpolate_GrowthBudget(t *testing.T) {
	opts := InterpolateOptions{Refs: true, Lookup: func(string) (string, bool) { return "温度", true }}
	for _, tc := range []struct {
		name        string
		limit       int
		input, want string
	}{
		{"UTF-8 byte boundary", 2, "${X}", "温度"},
		{"one byte over", 1, "${X}", ""},
		{"large static portion", 2, "before ${X} after", "before 温度 after"},
		{"shorter escape cannot refund", 1, "$${A}${X}", ""},
		{"count each reference insertion", 4, "${a.b}${a.b}", "1234567812345678"},
		{"cached reference still charged", 3, "${a.b}${a.b}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := map[string]any{"a": map[string]any{"b": "12345678"}, "v": tc.input}
			err := InterpolateWithLimit(opts, tc.limit)(root)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "interpolate v:") || !strings.Contains(err.Error(), "growth limit") || root["v"] != tc.input {
					t.Fatalf("expected atomic rejection, got %v, %v", root, err)
				}
			} else if err != nil || root["v"] != tc.want {
				t.Fatalf("got %v, %v; want %q", root, err, tc.want)
			}
		})
	}
}

func TestInterpolate_ReferenceWorkSharesBudget(t *testing.T) {
	// Resolving a.b into the reference cache and expanding a.b in the
	// tree each grow ${X} by one byte. Inserting the result costs nothing.
	opts := InterpolateOptions{Refs: true, Lookup: func(string) (string, bool) { return "hello", true }}
	for _, limit := range []int{1, 2} {
		root := map[string]any{"a": map[string]any{"b": "${X}"}, "copy": "${a.b}"}
		err := InterpolateWithLimit(opts, limit)(root)
		field := root["a"].(map[string]any)["b"]
		if limit == 1 {
			if err == nil || field != "${X}" || root["copy"] != "${a.b}" {
				t.Fatalf("expected atomic rejection: %v, %v", root, err)
			}
		} else if err != nil || field != "hello" || root["copy"] != "hello" {
			t.Fatalf("unexpected result at budget boundary: %v, %v", root, err)
		}
	}
}

func TestInterpolate_BudgetFailureIsAtomic(t *testing.T) {
	lookups := 0
	opts := InterpolateOptions{Lookup: func(string) (string, bool) {
		lookups++
		return "value", true
	}}
	expand := InterpolateWithLimit(opts, 1)
	child := map[string]any{"name": "${A}"}
	list := []any{child, "${B}${C}"}
	root := map[string]any{"items": list}
	err := expand(root)
	if err == nil || !strings.Contains(err.Error(), "interpolate items.1:") || strings.Contains(err.Error(), "value") {
		t.Fatalf("want path, not lookup value: %v", err)
	}
	if lookups != 2 || child["name"] != "${A}" || root["items"].([]any)[0].(map[string]any)["name"] != "${A}" || list[1] != "${B}${C}" {
		t.Fatalf("partial write or failure to stop: %v after %d lookups", root, lookups)
	}
	// A failed call does not consume the next root's budget.
	root = map[string]any{"items": list[:1]}
	if err := expand(root); err != nil || root["items"].([]any)[0].(map[string]any)["name"] != "value" || child["name"] != "${A}" {
		t.Fatalf("changed branch was not independently copied: %v (%v)", root, err)
	}
}

func TestInterpolate_LimitDefaults(t *testing.T) {
	opts := InterpolateOptions{Lookup: func(string) (string, bool) { return "expanded", true }}
	for _, expand := range []Func{Interpolate(opts), InterpolateWithLimit(opts, 0), InterpolateWithLimit(opts, 16<<20)} {
		root := map[string]any{"name": "${X}"}
		if err := expand(root); err != nil || root["name"] != "expanded" {
			t.Fatalf("default limit: %v, %v", root, err)
		}
	}
	opts.Lookup = func(string) (string, bool) { t.Fatal("invalid budget did not stop lookup"); return "", false }
	if err := InterpolateWithLimit(opts, -1)(map[string]any{"name": "${X}"}); err == nil {
		t.Fatal("accepted negative growth budget")
	}
}

func TestInterpolate_NoopZeroAllocSubtree(t *testing.T) {
	child := []any{"static", "$1", nil}
	root := map[string]any{"nested": map[string]any{"items": child}}
	expand := Interpolate(InterpolateOptions{Refs: true})
	if allocs := testing.AllocsPerRun(50, func() {
		if err := expand(root); err != nil {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("static transform allocated %v times", allocs)
	}
	got := root["nested"].(map[string]any)["items"].([]any)
	if &got[0] != &child[0] {
		t.Fatal("static subtree was cloned")
	}
}
