package fastconf

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/fastabc/fastconf/providers/source"
	"go.yaml.in/yaml/v3"
)

func TestYAMLBridge_FieldNamedInlineKeepsTypedHooks(t *testing.T) {
	type sub struct {
		Port int `yaml:"port"`
	}
	t.Run("struct", func(t *testing.T) {
		type cfg struct {
			Inline sub `yaml:"inline"`
		}
		st, err := Load[cfg](context.Background(), WithFS(fstest.MapFS{}), WithDecodeFormat(YAML),
			WithProvider(source.NewBytes("in", "json", []byte(`{"inline":{"port":"8080"}}`))))
		if err != nil {
			t.Fatal(err)
		}
		if st.Value().Inline.Port != 8080 {
			t.Fatalf("value=%+v", st.Value())
		}
	})
	t.Run("map", func(t *testing.T) {
		type cfg struct {
			Inline map[string]int `yaml:"inline"`
		}
		st, err := Load[cfg](context.Background(), WithFS(fstest.MapFS{}), WithDecodeFormat(YAML),
			WithProvider(source.NewBytes("in", "json", []byte(`{"inline":{"a":"8"}}`))))
		if err != nil {
			t.Fatal(err)
		}
		if st.Value().Inline["a"] != 8 {
			t.Fatalf("value=%+v", st.Value())
		}
	})
}

type countingBridgeValue struct{ calls *int }

func (v countingBridgeValue) MarshalJSON() ([]byte, error) {
	*v.calls++
	return []byte("7"), nil
}

func (v countingBridgeValue) MarshalYAML() (any, error) {
	*v.calls++
	return 7, nil
}

type accumulatingBridgeValue []int

func (v *accumulatingBridgeValue) UnmarshalJSON(data []byte) error {
	var n int
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	*v = append(*v, n)
	return nil
}

func (v *accumulatingBridgeValue) UnmarshalYAML(node *yaml.Node) error {
	var n int
	if err := node.Decode(&n); err != nil {
		return err
	}
	*v = append(*v, n)
	return nil
}

func TestUnknownWarnEncodesOnceAndRetriesFreshTarget(t *testing.T) {
	type config struct {
		Known accumulatingBridgeValue `json:"known" yaml:"known"`
	}
	for _, yamlBridge := range []bool{false, true} {
		calls := 0
		m := &Manager[config]{opts: options{unknownFields: UnknownWarn, yamlBridge: yamlBridge,
			logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
		p := &pipelineState[config]{merged: map[string]any{"known": countingBridgeValue{&calls}, "unknown": true}}
		if err := runDecode(context.Background(), m.evalDeps(), p); err != nil {
			t.Fatal(err)
		}
		if calls != 1 || len(p.target.Known) != 1 || p.target.Known[0] != 7 {
			t.Fatalf("yaml=%v: encodes=%d, decoded=%v", yamlBridge, calls, p.target.Known)
		}
		p.merged["known"] = "invalid"
		if err := runDecode(context.Background(), m.evalDeps(), p); err == nil {
			t.Fatalf("yaml=%v: retry hid type error", yamlBridge)
		}
	}
}

func TestHasUnknownFieldDiagnostic_RealDecoders(t *testing.T) {
	for _, yaml := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			tree map[string]any
			want bool
		}{
			{"unknown", map[string]any{"port": 1, "prot": 2}, true},
			{"type mismatch", map[string]any{"port": "bad"}, false},
			{"valid", map[string]any{"port": 1}, false},
		} {
			var target struct {
				Port int `json:"port" yaml:"port"`
			}
			err := decodeTestInput(tc.tree, &target, yaml, true)
			if tc.name != "valid" && err == nil {
				t.Fatalf("%s (yaml=%v) succeeded", tc.name, yaml)
			}
			if got := hasUnknownFieldDiagnostic(err); got != tc.want {
				t.Fatalf("%s (yaml=%v): hasUnknownFieldDiagnostic(%v) = %v, want %v", tc.name, yaml, err, got, tc.want)
			}
		}
	}
}

// decodeTestInput exercises the production encode/decode bridge for one test input.
func decodeTestInput[T any](m map[string]any, target *T, yamlBridge, rejectUnknownFields bool) error {
	input, err := encodeBridgeInput(m, yamlBridge)
	if err != nil {
		return err
	}
	defer input.release()
	return input.decode(target, rejectUnknownFields)
}

// Node stands in for another YAML library's node type, such as the one in
// gopkg.in/yaml.v3; only its name and package path matter.
type Node struct{}

// foreignNodeHook implements a node hook from another library, which the
// bridge (go.yaml.in/yaml/v3) never calls.
type foreignNodeHook struct{ Host string }

func (h *foreignNodeHook) UnmarshalYAML(*Node) error { h.Host = "hook"; return nil }

// bridgeNodeHook implements the node hook the bridge does call.
type bridgeNodeHook struct{ Host string }

func (h *bridgeNodeHook) UnmarshalYAML(n *yaml.Node) error { return n.Decode(&h.Host) }

type foreignHookConfig struct {
	DB struct {
		Addr foreignNodeHook `yaml:"addr"`
	} `yaml:"db"`
}

func TestYAMLBridgeRejectsForeignNodeHooks(t *testing.T) {
	// A mapping decodes field by field when the hook is skipped, so without
	// the check the mistake passes silently.
	src := WithProvider(source.NewBytes("in", "json", []byte(`{"db":{"addr":{"host":"x"}}}`)))
	_, err := Load[foreignHookConfig](context.Background(), WithFS(fstest.MapFS{}), WithDecodeFormat(YAML), src)
	if !errors.Is(err, ErrFastConf) {
		t.Fatalf("Load = %v; want construction error", err)
	}
	for _, want := range []string{"db.addr", reflect.TypeFor[Node]().PkgPath(), "go.yaml.in/yaml/v3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}

	// The JSON bridge never calls YAML hooks, so it has nothing to reject.
	if _, err := Load[foreignHookConfig](context.Background(), WithFS(fstest.MapFS{}), src); err != nil {
		t.Fatalf("JSON bridge Load = %v", err)
	}

	type ok struct {
		Addr bridgeNodeHook `yaml:"addr"`
	}
	st, err := Load[ok](context.Background(), WithFS(fstest.MapFS{}), WithDecodeFormat(YAML),
		WithProvider(source.NewBytes("in", "json", []byte(`{"addr":"y"}`))))
	if err != nil {
		t.Fatalf("bridge hook Load = %v", err)
	}
	if st.Value().Addr.Host != "y" {
		t.Fatalf("bridge hook not called: %+v", st.Value())
	}
}

func TestCustomEncodingCoversEveryYAMLLibrary(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[foreignHookConfig](), reflect.TypeFor[bridgeNodeHook]()} {
		if !hasCustomEncoding(typ) {
			t.Errorf("hasCustomEncoding(%v) = false; want true", typ)
		}
	}
	if hasCustomEncoding(reflect.TypeFor[snapshotConfig]()) {
		t.Error("hasCustomEncoding(snapshotConfig) = true; want false")
	}
}

func TestStrictMergeAndUnknownFieldPoliciesAreIndependent(t *testing.T) {
	type config struct {
		Port int `json:"port" yaml:"port"`
	}
	for _, bridge := range []Format{JSON, YAML} {
		t.Run(bridge.String(), func(t *testing.T) {
			files := fstest.MapFS{"conf.d/base/00.yaml": {Data: []byte("port: 7\nextra: true\n")}}
			load := func(mode UnknownFields, opts ...Option) error {
				opts = append(opts, WithFS(files), WithDecodeFormat(bridge), WithUnknownFields(mode))
				_, err := Load[config](context.Background(), opts...)
				return err
			}
			if err := load(UnknownIgnore, WithStrictMerge()); err != nil {
				t.Fatalf("strict merge rejected unknown struct field: %v", err)
			}
			if err := load(UnknownError); !errors.Is(err, ErrDecode) {
				t.Fatalf("loose merge ignored unknown field: %v", err)
			}
			files["conf.d/base/10.yaml"] = &fstest.MapFile{Data: []byte("port: {nested: 2}\n")}
			if err := load(UnknownIgnore, WithStrictMerge()); !errors.Is(err, ErrMerge) {
				t.Fatalf("ignored type conflict: %v", err)
			}
			if err := load(UnknownWarn); !errors.Is(err, ErrDecode) {
				t.Fatalf("unknown-key retry hid type error: %v", err)
			}
		})
	}
}

func TestPreviewDoesNotConsumeOrResetUnknownWarning(t *testing.T) {
	type config struct {
		Port int `json:"port"`
	}
	const file = "conf.d/base/00.yaml"
	files := fstest.MapFS{file: {Data: []byte("port: 7\n")}}
	var log strings.Builder
	ctx := context.Background()
	m, err := New[config](ctx, WithFS(files), WithLogger(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	check := func(preview, unknown bool, want int) {
		t.Helper()
		source := "port: 7\n"
		if unknown {
			source += "extra: true\n"
		}
		files[file] = &fstest.MapFile{Data: []byte(source)}
		var err error
		if preview {
			_, err = m.Plan(ctx)
		} else {
			err = m.Reload(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(log.String(), "configuration key has no matching field"); got != want {
			t.Fatalf("preview=%v unknown=%v: warnings=%d want=%d", preview, unknown, got, want)
		}
	}
	check(true, true, 0)
	check(false, true, 1)
	check(true, false, 1)
	check(false, true, 1)
	check(false, false, 1)
	check(false, true, 2)
}
