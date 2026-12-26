package fastconf

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/internal/testutil"
	"github.com/fastabc/fastconf/providers/source"
	"github.com/fastabc/fastconf/transform"
)

func TestPipelineStageObservability(t *testing.T) {
	tr := &testutil.RecordingTracer{}
	var events []StageFinished
	mgr, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.yaml": {Data: []byte("a: 1\n")}}), WithTracer(tr),
		WithObserver(observerFunc(func(_ context.Context, e Event) {
			if s, ok := e.(StageFinished); ok {
				events = append(events, s)
			}
		})))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	want := []string{"assemble", "merge", "transform", "secret", "defaults", "typed-hooks",
		"decode", "field-meta", "validate", "policy", "commit"}
	var stages []string
	for _, e := range events {
		stages = append(stages, e.Stage)
		if e.Err != nil || e.Trigger != TriggerInitial {
			t.Errorf("stage %q: err=%v trigger=%q", e.Stage, e.Err, e.Trigger)
		}
	}
	if !slices.Equal(stages, want) {
		t.Errorf("stage order = %v, want %v", stages, want)
	}

	spans := tr.Spans()
	if len(spans) != 1+len(want) {
		t.Fatalf("recorded %d spans, want %d", len(spans), 1+len(want))
	}
	for _, name := range append([]string{"reload"}, want...) {
		sp := tr.FindSpan("fastconf." + name)
		if sp == nil || !sp.Ended || sp.Err != nil {
			t.Errorf("span %q missing or incomplete: %+v", name, sp)
			continue
		}
		attr := "fastconf.reload.trigger"
		if name == "reload" {
			attr = "trigger"
		}
		if got := sp.Attrs[attr]; got != string(TriggerInitial) {
			t.Errorf("span %q attribute %q = %v, want %q", name, attr, got, TriggerInitial)
		}
	}
}

// observerFunc adapts a function to Observer for in-package tests (the
// observe package imports fastconf, so it cannot be used here).
type observerFunc func(context.Context, Event)

func (f observerFunc) Observe(ctx context.Context, e Event) { f(ctx, e) }

type cfgMigration struct {
	DSN string `yaml:"dsn"`
}

func TestStage_MigrationTransformRunsBeforeDecode(t *testing.T) {
	mfs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("url: postgres://x\n")},
	}
	chain, err := transform.NewChain(1,
		transform.Migration{From: 0, To: 1, Apply: func(m map[string]any) error {
			if v, ok := m["url"]; ok {
				m["dsn"] = v
				delete(m, "url")
			}
			return nil
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := New[cfgMigration](context.Background(),
		WithFS(mfs),
		WithTransform(func(m map[string]any) error {
			_, e := chain.Run(m)
			return e
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = mgr.Close() }()
	if got := mgr.Get().DSN; got != "postgres://x" {
		t.Fatalf("dsn = %q want postgres://x", got)
	}
}

type mkCfg struct {
	Containers []struct {
		Name  string `json:"name"`
		Image string `json:"image"`
		Port  int    `json:"port"`
	} `json:"containers"`
}

func TestStage_MergeKeys(t *testing.T) {
	fs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte(`
containers:
  - name: api
    image: img:v1
    port: 8080
  - name: sidecar
    image: side:v1
`)},
		"conf.d/overlays/prod/50.yaml": &fstest.MapFile{Data: []byte(`
containers:
  - name: api
    image: img:v2
`)},
	}
	mgr, err := New[mkCfg](context.Background(),
		WithFS(fs), WithProfile(Profile{Names: []string{"prod"}}),
		WithMergeKeys(map[string]string{"containers": "name"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	cfg := mgr.Get()
	if len(cfg.Containers) != 2 {
		t.Fatalf("expected 2 containers, got %d: %+v", len(cfg.Containers), cfg.Containers)
	}
	var api, sidecar bool
	for _, c := range cfg.Containers {
		if c.Name == "api" {
			api = true
			if c.Image != "img:v2" {
				t.Errorf("api.image = %q, want img:v2", c.Image)
			}
			if c.Port != 8080 {
				t.Errorf("api.port should be preserved: got %d", c.Port)
			}
		}
		if c.Name == "sidecar" {
			sidecar = true
		}
	}
	if !api || !sidecar {
		t.Errorf("missing containers: api=%v sidecar=%v", api, sidecar)
	}
}

func TestMergeKeysWithoutDirDiscovery(t *testing.T) {
	opts := []Option{
		WithoutDirDiscovery(),
		WithFS(fstest.MapFS{"conf.d/_meta.yaml": {Data: []byte("invalid: [")}}),
		WithMergeKeys(map[string]string{"containers": "name"}),
		WithProvider(
			source.NewBytes("base", "json", []byte(`{"containers":[{"name":"api","port":8080},{"name":"sidecar"}]}`)),
			source.NewBytes("overlay", "json", []byte(`{"containers":[{"name":"api","image":"v2"}]}`)),
		),
	}
	check := func(stage string, cfg *mkCfg, image string) {
		t.Helper()
		items := cfg.Containers
		if len(items) != 2 || items[0].Name != "api" || items[0].Port != 8080 ||
			items[0].Image != image || items[1].Name != "sidecar" {
			t.Errorf("%s: keyed merge lost fields or entries: %+v", stage, items)
		}
	}
	state, err := Load[mkCfg](t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	check("Load", state.Value(), "v2")
	m, err := New[mkCfg](t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	check("New", m.Get(), "v2")
	if err := m.Reload(t.Context(), WithOverride(map[string]any{
		"containers": []any{map[string]any{"name": "api", "image": "v3"}},
	})); err != nil {
		t.Fatal(err)
	}
	check("Reload", m.Get(), "v3")
	plan, err := m.Plan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check("Plan", plan.Proposed.Value(), "v2")
}

func TestStage_MetaMergeKeysApplyToReloadAndPlan(t *testing.T) {
	fs := fstest.MapFS{
		"conf.d/_meta.yaml": &fstest.MapFile{Data: []byte(`
spec:
  mergeKeys:
    containers: name
`)},
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte(`
containers:
  - name: api
    image: img:v1
    port: 8080
  - name: sidecar
    image: side:v1
`)},
		"conf.d/overlays/prod/50.yaml": &fstest.MapFile{Data: []byte(`
containers:
  - name: api
    image: img:v2
`)},
	}
	mgr, err := New[mkCfg](context.Background(),
		WithFS(fs), WithProfile(Profile{Names: []string{"prod"}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	cfg := mgr.Get()
	if len(cfg.Containers) != 2 {
		t.Fatalf("reload should preserve sidecar via meta mergeKeys, got %+v", cfg.Containers)
	}
	if cfg.Containers[0].Image != "img:v2" || cfg.Containers[0].Port != 8080 {
		t.Fatalf("reload merged api = %+v, want image v2 with preserved port", cfg.Containers[0])
	}

	fs["conf.d/overlays/prod/50.yaml"] = &fstest.MapFile{Data: []byte(`
containers:
  - name: api
    image: img:v3
`)}
	plan, err := mgr.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	proposed := plan.Proposed.Value()
	if len(proposed.Containers) != 2 {
		t.Fatalf("plan should preserve sidecar via meta mergeKeys, got %+v", proposed.Containers)
	}
	if proposed.Containers[0].Image != "img:v3" || proposed.Containers[0].Port != 8080 {
		t.Fatalf("plan merged api = %+v, want image v3 with preserved port", proposed.Containers[0])
	}
	if got := mgr.Get().Containers[0].Image; got != "img:v2" {
		t.Fatalf("Plan mutated live state: image = %q, want img:v2", got)
	}
}

// TestObserverEventsCostNothingWithoutObservers pins that a manager with no
// observers allocates no events: emit is guarded so event values are never
// boxed into the Event interface.
func TestObserverEventsCostNothingWithoutObservers(t *testing.T) {
	m := newRuntimeManager(t)
	allocs := testing.AllocsPerRun(50, func() {
		m.emitStage("merge", TriggerManual, time.Millisecond, nil)
		m.emitReload("r", TriggerManual, time.Millisecond, nil)
	})
	if allocs != 0 {
		t.Fatalf("emit helpers allocated %.0f times with no observers", allocs)
	}
}

// TestMergeKeysCachedPerMeta verifies: the combined _meta.yaml +
// WithMergeKeys table is built once per _meta.yaml content, not per reload,
// and rebuilt when _meta.yaml changes.
func TestMergeKeysCachedPerMeta(t *testing.T) {
	fs := fstest.MapFS{
		"conf.d/_meta.yaml":   &fstest.MapFile{Data: []byte("spec:\n  mergeKeys:\n    containers: name\n")},
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("a: 1\n")},
	}
	m, err := New[map[string]any](context.Background(), WithFS(fs), WithMergeKeys(map[string]string{"services": "id"}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	first, err := m.assembleForPlan(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.assembleForPlan(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if first.mergeKeys["containers"] != "name" || first.mergeKeys["services"] != "id" {
		t.Fatalf("combined mergeKeys = %v", first.mergeKeys)
	}
	if reflect.ValueOf(first.mergeKeys).UnsafePointer() != reflect.ValueOf(second.mergeKeys).UnsafePointer() {
		t.Fatal("mergeKeys rebuilt although _meta.yaml did not change")
	}
	fs["conf.d/_meta.yaml"] = &fstest.MapFile{Data: []byte("spec:\n  mergeKeys:\n    containers: id\n")}
	third, err := m.assembleForPlan(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if third.mergeKeys["containers"] != "id" {
		t.Fatalf("mergeKeys not rebuilt after _meta.yaml changed: %v", third.mergeKeys)
	}
}

type optionalMetaChild struct {
	Port int `json:"port" default:"9" fc:"min=1"`
}

type optionalMetaConfig struct {
	Child *optionalMetaChild `json:"child"`
}

type requiredMetaConfig struct {
	Child *optionalMetaChild `json:"child" fc:"required"`
}

func TestOptionalMetadataParentStaysNil(t *testing.T) {
	m, err := New[optionalMetaConfig](context.Background(), WithFS(emptyFS()), WithProvider(source.NewBytes("input", "json", []byte(`{}`))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if m.Get().Child != nil {
		t.Fatal("default instantiated absent optional parent")
	}
	before := m.Snapshot()
	if err := m.Reload(context.Background(), WithOverride(map[string]any{"child": map[string]any{"port": -1}})); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid existing child accepted")
	}
	if m.Snapshot() != before {
		t.Fatal("failed reload published")
	}
	if err := m.Reload(context.Background(), WithOverride(map[string]any{"child": map[string]any{}})); err != nil {
		t.Fatal(err)
	}
	if m.Get().Child == nil || m.Get().Child.Port != 9 {
		t.Fatal("existing parent did not receive default")
	}
}

func TestRequiredMetadataParentRejectsNil(t *testing.T) {
	_, err := New[requiredMetaConfig](context.Background(), WithFS(emptyFS()), WithProvider(source.NewBytes("input", "json", []byte(`{}`))))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("required parent error=%v", err)
	}
}

func TestMetadataPointerTarget(t *testing.T) {
	m, err := New[*optionalMetaConfig](context.Background(), WithFS(emptyFS()), WithProvider(source.NewBytes("input", "json", []byte(`{}`))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if *m.Get() == nil || (*m.Get()).Child != nil {
		t.Fatal("pointer target changed")
	}
}

// When patch paths cannot be read for provenance, the patch still applies and
// the missing origins are logged at Debug instead of disappearing silently.
func TestMergeLogsUnreadablePatchPaths(t *testing.T) {
	var logs bytes.Buffer
	m, err := New[map[string]any](context.Background(), WithFS(fstest.MapFS{
		"conf.d/base/00.yaml":       {Data: []byte("a: 1\n")},
		"conf.d/base/10.patch.json": {Data: []byte(`[{"op":"add","path":"/b","value":2,"PATH":5}]`)},
	}), WithProvenance(ProvenanceFull),
		WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if _, ok := (*m.Get())["b"]; !ok {
		t.Fatalf("patch not applied: %v", *m.Get())
	}
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "level=DEBUG") && strings.Contains(line, "10.patch.json") {
			return
		}
	}
	t.Fatalf("no debug log naming the patch:\n%s", logs.String())
}
