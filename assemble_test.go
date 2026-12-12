package fastconf

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/testutil"
	"github.com/fastabc/fastconf/providers/source"
)

func TestAssemble_RegistersDirectoriesBeforeFailure(t *testing.T) {
	failure := errors.New("source unavailable")
	provider := testutil.NewFakeProvider("failing", 0, nil)
	provider.LoadErr = failure
	for _, tc := range []struct {
		name string
		fs   fstest.MapFS
		opts []Option
		want error
	}{
		{"generator", fstest.MapFS{"conf.d/base/app.yaml": {Data: []byte("x: 1\n")}}, []Option{WithGenerator(assemblyErrorGenerator{failure})}, failure},
		{"provider", fstest.MapFS{"conf.d/base/app.yaml": {Data: []byte("x: 1\n")}}, []Option{WithProvider(provider)}, failure},
		{"no sources", fstest.MapFS{}, nil, ErrNoSources},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := append([]Option{WithFS(tc.fs)}, tc.opts...)
			m, err := newManager[map[string]any](context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			defer m.lifetimeCancel()
			var registered []string
			_, err = m.assembleForReload(context.Background(), "", func(dir string) {
				registered = append(registered, dir)
			}, [32]byte{})
			if !errors.Is(err, tc.want) {
				t.Fatalf("assembly error = %v; want %v", err, tc.want)
			}
			if !slices.Contains(registered, "conf.d/base") {
				t.Fatalf("failure skipped directory registration: %v", registered)
			}
		})
	}
}

type assemblyErrorGenerator struct{ err error }

func (assemblyErrorGenerator) Name() string { return "failing" }
func (g assemblyErrorGenerator) Generate(context.Context) ([]contracts.RawLayer, error) {
	return nil, g.err
}

// countingProvider wraps a static map and counts Load calls.
type countingProvider struct {
	loads atomic.Int64
	data  map[string]any
}

// TestAssemble_CtxCanceled_NoProviderCalled verifies that assemble returns
// context.Canceled immediately without ever calling
// Provider.Load when the context is already done.
func TestAssemble_CtxCanceled_NoProviderCalled(t *testing.T) {
	cp := &countingProvider{data: map[string]any{"x": 1}}

	mfs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("x: 1\n")},
	}
	m, err := New[map[string]any](context.Background(),
		WithFS(mfs),
		WithProvider(cp),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = m.Close() }()

	// Capture the load count after successful New (includes the initial reload).
	baseline := cp.loads.Load()

	// Cancel a fresh context BEFORE calling assemble.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = m.assembleForPlan(canceledCtx, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("assemble(canceledCtx) err = %v, want context.Canceled", err)
	}

	// Provider.Load must NOT have been called between the cancel and the assert.
	if delta := cp.loads.Load() - baseline; delta != 0 {
		t.Fatalf("Provider.Load called %d time(s) after context canceled; want 0", delta)
	}
}

func (c *countingProvider) Name() string { return "counting" }

func (c *countingProvider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: 0}
}

func (c *countingProvider) Load(_ context.Context) (contracts.Snapshot, error) {
	c.loads.Add(1)
	out := make(map[string]any, len(c.data))
	for k, v := range c.data {
		out[k] = v
	}
	return contracts.Snapshot{Map: out}, nil
}

type generatedConfig struct {
	App struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Commit  string `json:"commit"`
	} `json:"app"`
}

func TestGenerator_RawLayerPriority(t *testing.T) {
	low := contracts.RawLayer{Name: "low", Codec: "yaml", Data: []byte("k: low\n"), Priority: 10}
	high := contracts.RawLayer{Name: "high", Codec: "yaml", Data: []byte("k: high\n"), Priority: 90}
	for _, tc := range []struct {
		name   string
		layers []contracts.RawLayer
	}{
		{"ascending", []contracts.RawLayer{low, high}},
		{"descending", []contracts.RawLayer{high, low}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := Load[map[string]any](context.Background(), WithFS(fstest.MapFS{"conf.d/base/00.yaml": {Data: []byte("k: file\n")}}), WithGenerator(priorityGen{tc.layers}))
			if err != nil {
				t.Fatal(err)
			}
			if got := (*snap.Value())["k"]; got != "high" {
				t.Fatalf("merged k=%v; want high", got)
			}
			priorities := map[string]int{}
			for _, source := range snap.Sources() {
				if source.Kind == LayerGenerator {
					priorities[source.Path] = source.Priority
				}
			}
			if priorities["gen://prio/low"] != 7010 || priorities["gen://prio/high"] != 7090 {
				t.Fatalf("generator sources=%v", priorities)
			}
		})
	}
}

type priorityGen struct{ layers []contracts.RawLayer }

func (priorityGen) Name() string { return "prio" }

func (g priorityGen) Generate(context.Context) ([]contracts.RawLayer, error) { return g.layers, nil }

func TestGenerator_OverlaysFiles(t *testing.T) {
	fs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte(`
app:
  name: "fastconf"
  version: "0.0.0"
`)},
	}
	mgr, err := New[generatedConfig](context.Background(),
		WithFS(fs),
		WithGenerator(buildInfoGen{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	got := mgr.Get()
	if got.App.Name != "fastconf" {
		t.Fatalf("name should come from file: got %q", got.App.Name)
	}
	if got.App.Version != "1.2.3" {
		t.Fatalf("generator should win on version: got %q", got.App.Version)
	}
	if got.App.Commit != "abc" {
		t.Fatalf("generator should set commit: got %q", got.App.Commit)
	}
}

type buildInfoGen struct{}

func (buildInfoGen) Name() string { return "buildinfo" }

func (buildInfoGen) Generate(_ context.Context) ([]contracts.RawLayer, error) {
	return []contracts.RawLayer{{
		Name:  "info",
		Codec: "json",
		Data:  []byte(`{"app":{"version":"1.2.3","commit":"abc"}}`),
	}}, nil
}

func TestProfile_ProfilesMatchExpression(t *testing.T) {
	type cfg struct {
		Name string `yaml:"name"`
	}
	mfs := fstest.MapFS{
		"conf.d/base/00.yaml":                &fstest.MapFile{Data: []byte("name: base\n")},
		"conf.d/overlays/prod-eu/_meta.yaml": &fstest.MapFile{Data: []byte("match: prod & eu\n")},
		"conf.d/overlays/prod-eu/00.yaml":    &fstest.MapFile{Data: []byte("name: prod-eu\n")},
		"conf.d/overlays/prod-us/_meta.yaml": &fstest.MapFile{Data: []byte("match: prod & us\n")},
		"conf.d/overlays/prod-us/00.yaml":    &fstest.MapFile{Data: []byte("name: prod-us\n")},
		"conf.d/overlays/canary/_meta.yaml":  &fstest.MapFile{Data: []byte("match: canary\n")},
		"conf.d/overlays/canary/00.yaml":     &fstest.MapFile{Data: []byte("name: canary\n")},
	}
	mgr, err := New[cfg](context.Background(),
		WithFS(mfs), WithDir("conf.d"),
		WithProfile(Profile{Names: []string{"prod", "eu"}}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = mgr.Close() }()
	if got := mgr.Get().Name; got != "prod-eu" {
		t.Fatalf("expected prod-eu overlay to win, got %q", got)
	}
}

func TestProfile_FallbackToNameMembership(t *testing.T) {
	type cfg struct {
		Name string `yaml:"name"`
	}
	mfs := fstest.MapFS{
		"conf.d/base/00.yaml":          &fstest.MapFile{Data: []byte("name: base\n")},
		"conf.d/overlays/prod/00.yaml": &fstest.MapFile{Data: []byte("name: prod\n")},
		"conf.d/overlays/dev/00.yaml":  &fstest.MapFile{Data: []byte("name: dev\n")},
	}
	mgr, err := New[cfg](context.Background(),
		WithFS(mfs), WithDir("conf.d"),
		WithProfile(Profile{Names: []string{"prod"}}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = mgr.Close() }()
	if got := mgr.Get().Name; got != "prod" {
		t.Fatalf("name-membership fallback failed, got %q", got)
	}
}

func TestProfile_GlobalProfileExpr(t *testing.T) {
	type cfg struct {
		Name string `yaml:"name"`
	}
	mfs := fstest.MapFS{
		"conf.d/base/00.yaml":               &fstest.MapFile{Data: []byte("name: base\n")},
		"conf.d/overlays/prod/00.yaml":      &fstest.MapFile{Data: []byte("name: prod\n")},
		"conf.d/overlays/canary/_meta.yaml": &fstest.MapFile{Data: []byte("match: prod\n")},
		"conf.d/overlays/canary/00.yaml":    &fstest.MapFile{Data: []byte("name: canary\n")},
	}
	mgr, err := New[cfg](context.Background(),
		WithFS(mfs), WithDir("conf.d"),
		WithProfile(Profile{Names: []string{"prod"}, Match: "!canary"}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = mgr.Close() }()
	if got := mgr.Get().Name; got != "prod" {
		t.Fatalf("global expr should suppress canary, got %q", got)
	}
}

// revisionOnlyProvider reports a revision with no document.
type revisionOnlyProvider struct{}

func (revisionOnlyProvider) Name() string { return "empty" }
func (revisionOnlyProvider) Load(context.Context) (contracts.Snapshot, error) {
	return contracts.Snapshot{Revision: "r7"}, nil
}

// A nil Map contributes no keys but keeps the provider in Sources and its
// revision in Cause().Revisions.
func TestAssemble_NilMapKeepsRevision(t *testing.T) {
	m, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.yaml": {Data: []byte("x: 1\n")}}),
		WithProvider(revisionOnlyProvider{}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	s := m.Snapshot()
	if got := s.Cause().Revisions["empty"]; got != "r7" {
		t.Fatalf("Cause().Revisions = %v; want empty=r7", s.Cause().Revisions)
	}
	if !slices.ContainsFunc(s.Sources(), func(r SourceRef) bool { return r.Path == "provider://empty" && r.Revision == "r7" }) {
		t.Fatalf("Sources() = %+v; want provider://empty", s.Sources())
	}
	if got := *s.Value(); len(got) != 1 || fmt.Sprint(got["x"]) != "1" {
		t.Fatalf("value = %v; want only x", got)
	}
}

type ctxErrGenerator struct{}

func (ctxErrGenerator) Name() string { return "slow" }
func (ctxErrGenerator) Generate(ctx context.Context) ([]contracts.RawLayer, error) {
	<-ctx.Done()
	return nil, fmt.Errorf("generate: %w", ctx.Err())
}

// A reload that times out in a generator is a context error, not a source
// failure, matching providers.
func TestAssemble_GeneratorCtxErrorIsNotErrProvider(t *testing.T) {
	m, err := newManager[map[string]any](context.Background(),
		[]Option{WithFS(emptyFS()), WithGenerator(ctxErrGenerator{})})
	if err != nil {
		t.Fatal(err)
	}
	defer m.lifetimeCancel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = m.assembleGeneratorLayers(ctx)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrProvider) {
		t.Fatalf("err = %v; want context.Canceled without ErrProvider", err)
	}
}

func TestYAMLExtraDocumentPreservesSnapshot(t *testing.T) {
	ctx := context.Background()
	files := fstest.MapFS{"conf.d/base/00.yaml": {Data: []byte("a: 1\n")}}
	m, err := New[map[string]any](ctx, WithFS(files))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before := m.Snapshot()
	files["conf.d/base/10.patch.yaml"] = &fstest.MapFile{Data: []byte("- op: replace\r  path: /a\r  value: 2\r---\r- op: remove\r  path: /a\r")}
	if err = m.Reload(ctx); !errors.Is(err, ErrDecode) || m.Snapshot() != before {
		t.Fatalf("multi-document patch: err=%v, published=%t", err, m.Snapshot() != before)
	}
}

type borrowedDocument map[string]any

func (d borrowedDocument) Decode([]byte) (map[string]any, error) { return d, nil }

func TestCustomDecoderRetainsTree(t *testing.T) {
	const name = "borrowed-test"
	ctx := context.Background()
	for _, entry := range []string{"file", "source", "generator", "discovery"} {
		t.Run(entry, func(t *testing.T) {
			input := borrowedDocument{"list": []any{map[string]any{"key": "before"}}}
			codec.Register(name, input)
			codec.RegisterExt(name, name)
			leaf := func(tree map[string]any) map[string]any { return tree["list"].([]any)[0].(map[string]any) }
			transformed := WithTransform(func(tree map[string]any) error {
				node := leaf(tree)
				if node["key"] != "before" {
					return errors.New("decoder cache was mutated")
				}
				node["key"] = "after"
				return nil
			})
			data := []byte("fixed")
			files := fstest.MapFS{}
			opts := []Option{WithFS(files), transformed}
			switch entry {
			case "file":
				path := "input." + name
				files[path] = &fstest.MapFile{Data: data}
				got, err := LoadFile[map[string]any](path, opts...)
				if err != nil || leaf(*got)["key"] != "after" {
					t.Fatalf("file: %v %v", got, err)
				}
			case "source":
				opts = append(opts, WithProvider(source.NewBytes("bytes", name, data)))
			case "generator":
				opts = append(opts, WithGenerator(priorityGen{[]contracts.RawLayer{{Name: "one", Codec: name, Data: data}}}))
			case "discovery":
				files["conf.d/base/one."+name] = &fstest.MapFile{Data: data}
			}
			if entry != "file" {
				m, err := New[map[string]any](ctx, opts...)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = m.Close() }()
				for range 2 {
					plan, err := m.Plan(ctx)
					if err != nil || leaf(*plan.Proposed.Value())["key"] != "after" {
						t.Fatalf("preview: %v", err)
					}
				}
				if leaf(*m.Get())["key"] != "after" {
					t.Fatal("transform not applied")
				}
			}
			if leaf(input)["key"] != "before" {
				t.Fatal("transform wrote through to decoder cache")
			}
		})
	}
}

func TestSharedDecoderIsolationAcrossManagersAndFailedPlans(t *testing.T) {
	const name = "shared-failure-test"
	tree := borrowedDocument{"nested": map[string]any{"key": "baseline"}}
	codec.Register(name, tree)
	codec.RegisterExt(name, name)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rejected := errors.New("reject preview")
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, id := range []string{"one", "two"} {
		fail := false
		m, err := New[map[string]any](ctx, WithFS(fstest.MapFS{}),
			WithProvider(source.NewBytes(id, name, []byte("fixed"))),
			WithTransform(func(tree map[string]any) error {
				node := tree["nested"].(map[string]any)
				if node["key"] != "baseline" {
					return errors.New("borrowed tree mutated")
				}
				node["key"] = id
				if fail {
					return rejected
				}
				return nil
			}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Close() })
		fail = true
		go func() {
			select {
			case <-start:
			case <-ctx.Done():
				return
			}
			before := m.Snapshot()
			_, err := m.Plan(ctx)
			if !errors.Is(err, rejected) || m.Snapshot() != before || (*m.Get())["nested"].(map[string]any)["key"] != id {
				results <- fmt.Errorf("%s: unexpected failed plan/state: %v", id, err)
				return
			}
			results <- nil
		}()
	}
	close(start)
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if tree["nested"].(map[string]any)["key"] != "baseline" {
		t.Fatal("failed plan changed decoder input")
	}
}
