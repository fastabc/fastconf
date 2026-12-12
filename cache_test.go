package fastconf

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/internal/scan"
	"github.com/fastabc/fastconf/internal/testutil"
)

type fingerprintConfig struct {
	Name string `json:"name"`
	Seq  int64  `json:"seq"`
}

var fpDecodeCalls atomic.Int64

type fpDecoded struct {
	Seq int64 `json:"seq"`
}

func (c *fpDecoded) UnmarshalJSON([]byte) error {
	c.Seq = fpDecodeCalls.Add(1)
	return nil
}

func TestInputFingerprint_NeverSkipsCustomDecode(t *testing.T) {
	type config struct {
		Value fpDecoded `json:"value"`
	}
	m, err := New[config](context.Background(), WithFS(fstest.MapFS{
		"conf.d/base/0.json": {Data: []byte(`{"value":{}}`)},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before := m.Get().Value.Seq
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Get().Value.Seq == before {
		t.Fatal("custom UnmarshalJSON was skipped for unchanged files")
	}
}

type replacingFingerprintCodec struct{ replacement bool }

func (c replacingFingerprintCodec) Decode([]byte) (map[string]any, error) {
	if !c.replacement {
		codec.Register("fingerprint-replacement", replacingFingerprintCodec{replacement: true})
	}
	return map[string]any{"replacement": c.replacement}, nil
}

func TestInputFingerprint_CodecChangesDuringAssembly(t *testing.T) {
	codec.RegisterExt("fpreplacement", "fingerprint-replacement")
	codec.Register("fingerprint-replacement", replacingFingerprintCodec{})
	m, err := New[map[string]any](context.Background(), WithFS(fstest.MapFS{
		"conf.d/base/0.fpreplacement": {Data: []byte("same input")},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := (*m.Get())["replacement"]; got != true {
		t.Fatalf("registered codec was skipped: replacement = %v", got)
	}
}

// mergeSpans counts fastconf.merge spans; a short-circuited reload runs no
// stage. A tracer is used rather than an observer because observers are
// owed StageFinished events and so disable the short-circuit.
func mergeSpans(tr *testutil.RecordingTracer) int {
	n := 0
	for _, sp := range tr.Spans() {
		if sp.Name == "fastconf.merge" {
			n++
		}
	}
	return n
}

func fpFS() fstest.MapFS {
	return fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("name: a\n")}}
}

// TestInputFingerprint_SkipsUnchangedFileOnlyReload verifies: when
// every layer is a file whose bytes did not change and no user code runs in
// the pipeline, a reload skips merge through hash.
func TestInputFingerprint_SkipsUnchangedFileOnlyReload(t *testing.T) {
	tr := &testutil.RecordingTracer{}
	fs := fpFS()
	m, err := New[fingerprintConfig](context.Background(), WithFS(fs), WithTracer(tr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := mergeSpans(tr); got != 1 {
		t.Fatalf("merge ran %d times; want 1 (the unchanged reload is short-circuited)", got)
	}
	fs["conf.d/base/00.yaml"] = &fstest.MapFile{Data: []byte("name: b\n")}
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mergeSpans(tr) != 2 || m.Get().Name != "b" {
		t.Fatalf("changed file must run the pipeline: merges=%d name=%q", mergeSpans(tr), m.Get().Name)
	}
}

// TestInputFingerprint_NeverSkipsExternalState: a transform that reads
// external state must run on every reload, even with identical files.
func TestInputFingerprint_NeverSkipsExternalState(t *testing.T) {
	var external atomic.Int64
	m, err := New[fingerprintConfig](context.Background(), WithFS(fpFS()), WithTransform(func(root map[string]any) error {
		root["seq"] = external.Add(1)
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	for want := int64(2); want <= 3; want++ {
		if err := m.Reload(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := m.Get().Seq; got != want {
			t.Fatalf("seq = %d; want %d — a transform reading external state was short-circuited", got, want)
		}
	}
}

type fpDefaulted struct {
	Name string `json:"name"`
	Seq  int64  `json:"seq"`
}

var fpDefaulterCalls atomic.Int64

func (c *fpDefaulted) Defaults() { c.Seq = fpDefaulterCalls.Add(1) }

// TestInputFingerprint_NeverSkipsDefaulter: a Defaulter may compute values
// from external state, so it disables the short-circuit.
func TestInputFingerprint_NeverSkipsDefaulter(t *testing.T) {
	m, err := New[fpDefaulted](context.Background(), WithFS(fpFS()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before := m.Get().Seq
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Get().Seq == before {
		t.Fatal("Defaulter did not run on reload: short-circuited")
	}
}

// TestInputFingerprint_RollbackInvalidates: after a rollback the live state
// no longer matches the last inputs, so an unchanged reload must run and
// republish the file state.
func TestInputFingerprint_RollbackInvalidates(t *testing.T) {
	fs := fpFS()
	m, err := New[fingerprintConfig](context.Background(), WithFS(fs), WithHistory(4))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	fs["conf.d/base/00.yaml"] = &fstest.MapFile{Data: []byte("name: b\n")}
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.History().Rollback(context.Background(), m.History().List()[0]); err != nil {
		t.Fatal(err)
	}
	if m.Get().Name != "a" {
		t.Fatalf("rollback name = %q", m.Get().Name)
	}
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Get().Name != "b" {
		t.Fatalf("reload after rollback stayed on %q; want the file state b", m.Get().Name)
	}
}

// TestInputFingerprint_OverrideNotSkipped: a one-shot override layer is not
// a file and always runs the pipeline.
func TestInputFingerprint_OverrideNotSkipped(t *testing.T) {
	m, err := New[fingerprintConfig](context.Background(), WithFS(fpFS()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Reload(context.Background(), WithOverride(map[string]any{"name": "o"})); err != nil {
		t.Fatal(err)
	}
	if m.Get().Name != "o" {
		t.Fatalf("override name = %q", m.Get().Name)
	}
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Get().Name != "a" {
		t.Fatalf("reload after override stayed on %q; want the file state a", m.Get().Name)
	}
}

type stageDependentObserverFunc func(context.Context, Event)

func (f stageDependentObserverFunc) Observe(ctx context.Context, e Event) { f(ctx, e) }
func (stageDependentObserverFunc) RequireFullPipeline() bool              { return true }

// TestInputFingerprint_ObserversSeeStages verifies that a passive observer
// preserves the unchanged-input shortcut while a StageDependentObserver forces
// every stage to run and report.
func TestInputFingerprint_ObserversSeeStages(t *testing.T) {
	t.Run("passive observer keeps shortcut", func(t *testing.T) {
		var merges atomic.Int64
		m, err := New[fingerprintConfig](context.Background(), WithFS(fpFS()), WithObserver(observerFunc(func(_ context.Context, e Event) {
			if s, ok := e.(StageFinished); ok && s.Stage == "merge" {
				merges.Add(1)
			}
		})))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = m.Close() }()
		if err := m.Reload(context.Background()); err != nil {
			t.Fatal(err)
		}
		if merges.Load() != 1 {
			t.Fatalf("passive observer saw %d merge stages; want 1", merges.Load())
		}
	})
	t.Run("stage-dependent observer runs full pipeline", func(t *testing.T) {
		var merges atomic.Int64
		m, err := New[fingerprintConfig](context.Background(), WithFS(fpFS()), WithObserver(stageDependentObserverFunc(func(_ context.Context, e Event) {
			if s, ok := e.(StageFinished); ok && s.Stage == "merge" {
				merges.Add(1)
			}
		})))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = m.Close() }()
		if err := m.Reload(context.Background()); err != nil {
			t.Fatal(err)
		}
		if merges.Load() != 2 {
			t.Fatalf("stage-dependent observer saw %d merge stages; want 2", merges.Load())
		}
	})
}

// TestInputFingerprint_ProfileEnvChangeRuns: switching $APP_PROFILE selects
// different overlay files, so the fingerprint differs and the reload runs.
func TestInputFingerprint_ProfileEnvChangeRuns(t *testing.T) {
	t.Setenv("FP_PROFILE", "")
	fs := fstest.MapFS{
		"conf.d/base/00.yaml":          &fstest.MapFile{Data: []byte("name: base\n")},
		"conf.d/overlays/prod/00.yaml": &fstest.MapFile{Data: []byte("name: prod\n")},
	}
	m, err := New[fingerprintConfig](context.Background(), WithFS(fs), WithProfile(Profile{Env: "FP_PROFILE"}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	t.Setenv("FP_PROFILE", "prod")
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Get().Name != "prod" {
		t.Fatalf("name = %q after switching profile; want prod", m.Get().Name)
	}
}

// TestInputFingerprint_FailedReloadDoesNotPoison: a failed reload leaves the
// fingerprint of the published state, so restoring the file skips again and
// a fixed file publishes.
func TestInputFingerprint_FailedReloadDoesNotPoison(t *testing.T) {
	fs := fpFS()
	m, err := New[fingerprintConfig](context.Background(), WithFS(fs))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	fs["conf.d/base/00.yaml"] = &fstest.MapFile{Data: []byte("name: [\n")}
	if err := m.Reload(context.Background()); err == nil {
		t.Fatal("broken file should fail the reload")
	}
	fs["conf.d/base/00.yaml"] = &fstest.MapFile{Data: []byte("name: c\n")}
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Get().Name != "c" {
		t.Fatalf("name = %q; want c", m.Get().Name)
	}
}

type countingLayerCodec struct {
	calls *atomic.Int64
	value string
}

func (c countingLayerCodec) Decode(data []byte) (map[string]any, error) {
	c.calls.Add(1)
	return map[string]any{"nested": map[string]any{"value": c.value + string(data)}, "list": []any{map[string]any{"value": "original"}}}, nil
}

func TestFileLayerCacheInvalidation(t *testing.T) {
	var calls atomic.Int64
	const name = "layer-cache-test"
	codec.Register(name, countingLayerCodec{&calls, "old:"})
	codec.RegisterExt("cachetest", name)
	fs := fstest.MapFS{"conf.d/base/.keep": &fstest.MapFile{}, "conf.d/base/a.cachetest": &fstest.MapFile{Data: []byte("one")}}
	m, err := New[map[string]any](context.Background(), func(o *options) { o.fsys = fs })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	scan := scan.Options{FS: fs}
	check := func(want string, count int64) {
		t.Helper()
		layers, err := m.assembleFileLayers(scan)
		if err != nil || len(layers) != 1 {
			t.Fatalf("layers=%v err=%v", layers, err)
		}
		if err := m.decodeFileLayers(context.Background(), layers); err != nil {
			t.Fatal(err)
		}
		raw := layers[0].cachedLayer.cloneTree()
		if got := raw["nested"].(map[string]any)["value"]; got != want {
			t.Fatalf("value=%v want=%v", got, want)
		}
		if got := raw["list"].([]any)[0].(map[string]any)["value"]; got != "original" {
			t.Fatalf("cached slice corrupted: %v", got)
		}
		raw["nested"].(map[string]any)["value"] = "mutated"
		raw["list"].([]any)[0].(map[string]any)["value"] = "mutated"
		if calls.Load() != count {
			t.Fatalf("decode calls=%d want=%d", calls.Load(), count)
		}
	}
	check("old:one", 1)
	check("old:one", 1)
	// Same size and mtime: contents, not metadata, determine invalidation.
	fs["conf.d/base/a.cachetest"].Data = []byte("two")
	check("old:two", 2)
	codec.Register(name, countingLayerCodec{&calls, "new:"})
	check("new:two", 3)
	delete(fs, "conf.d/base/a.cachetest")
	layers, err := m.assembleFileLayers(scan)
	if err != nil || len(layers) != 0 {
		t.Fatalf("deleted file: %v %v", layers, err)
	}
	fs["conf.d/base/a.cachetest"] = &fstest.MapFile{Data: []byte("two")}
	check("new:two", 3)
}

func TestLayerCacheBoundAndAdmission(t *testing.T) {
	var calls atomic.Int64
	dec := countingLayerCodec{&calls, ""}
	var cache layerCache
	for i := 0; i < maxCachedLayers+10; i++ {
		layer := scan.Layer{Path: fmt.Sprint(i), Codec: "test", Bytes: []byte("original")}
		raw, err := cache.getOrDecode(layer, sha256.Sum256(layer.Bytes), dec, 0)
		if err != nil || raw == nil || raw.tree["nested"].(map[string]any)["value"] != "original" {
			t.Fatalf("decode %d: %v %v", i, raw, err)
		}
		if len(cache.entries) > maxCachedLayers {
			t.Fatal("cache exceeded bound")
		}
	}
	before := calls.Load()
	layer := scan.Layer{Path: "overflow", Codec: "test", Bytes: []byte("original")}
	if _, err := cache.getOrDecode(layer, sha256.Sum256(layer.Bytes), dec, 0); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before+1 {
		t.Fatal("overflow layer was not decoded")
	}
	if _, err := cache.getOrDecode(layer, sha256.Sum256(layer.Bytes), dec, 0); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before+2 {
		t.Fatal("overflow layer unexpectedly entered cache")
	}
	// The codec name is independently part of the key.
	layer.Codec = "other"
	if _, err := cache.getOrDecode(layer, sha256.Sum256(layer.Bytes), dec, 0); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before+3 {
		t.Fatal("codec name was omitted from key")
	}
}

func TestLayerCachePipelineMutationAndFailure(t *testing.T) {
	var fail bool
	rejected := errors.New("rejected")
	mutate := func(raw map[string]any) error {
		nested := raw["list"].([]any)[0].(map[string]any)
		nested["value"] = nested["value"].(string) + "!"
		if fail {
			return rejected
		}
		return nil
	}
	fs := fstest.MapFS{"conf.d/base/a.yaml": &fstest.MapFile{Data: []byte("list:\n  - value: original\n")}}
	m, err := New[map[string]any](context.Background(), func(o *options) { o.fsys = fs; o.transforms = []func(map[string]any) error{mutate} })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	original := m.Snapshot()
	fail = true
	if err := m.Reload(context.Background()); !errors.Is(err, rejected) {
		t.Fatalf("error=%v", err)
	}
	if m.Snapshot() != original {
		t.Fatal("failed reload published")
	}
	fail = false
	for i := 0; i < 3; i++ {
		plan, err := m.Plan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if plan.Proposed.Hash() != original.Hash() {
			t.Fatal("preview mutated cache")
		}
		if err := m.Reload(context.Background()); err != nil {
			t.Fatal(err)
		}
		if m.Snapshot() != original {
			t.Fatal("unchanged reload mutated cache")
		}
	}
	// A malformed file must fail every time and must not replace the snapshot.
	fs["conf.d/base/a.yaml"].Data = []byte("list: [")
	for i := 0; i < 2; i++ {
		if err := m.Reload(context.Background()); err == nil {
			t.Fatal("invalid file accepted")
		}
		if m.Snapshot() != original {
			t.Fatal("decode failure published")
		}
	}
	fs["conf.d/base/a.yaml"].Data = []byte("list:\n  - value: original\n")
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Snapshot() != original {
		t.Fatal("restoring file changed snapshot")
	}
}

func TestLayerCacheConcurrentRegistration(t *testing.T) {
	const name = "layer-cache-concurrent"
	var calls atomic.Int64
	codec.RegisterExt("cacheconcurrent", name)
	codec.Register(name, countingLayerCodec{&calls, "initial:"})
	m, err := New[map[string]any](context.Background(), func(o *options) {
		o.fsys = fstest.MapFS{
			"conf.d/base/a.cacheconcurrent": &fstest.MapFile{Data: []byte("data")},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			codec.Register(name, countingLayerCodec{&calls, fmt.Sprint(i)})
		}
	}()
	for i := 0; i < 100; i++ {
		if err := m.Reload(context.Background()); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	codec.Register(name, countingLayerCodec{&calls, "final:"})
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := (*m.Get())["nested"].(map[string]any)["value"]; got != "final:data" {
		t.Fatalf("stale codec result: %v", got)
	}
}

func TestLayerCacheKeepsLatestVersion(t *testing.T) {
	var calls atomic.Int64
	dec := countingLayerCodec{&calls, ""}
	var cache layerCache
	layer := scan.Layer{Path: "same", Codec: "test"}
	for _, version := range []string{"one", "two", "one"} {
		layer.Bytes = []byte(version)
		entry, err := cache.getOrDecode(layer, sha256.Sum256(layer.Bytes), dec, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got := entry.tree["nested"].(map[string]any)["value"]; got != version {
			t.Fatalf("value=%v, want %s", got, version)
		}
		if len(cache.entries) != 1 {
			t.Fatalf("retained history: %d entries", len(cache.entries))
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("reverted content should decode again, calls=%d", calls.Load())
	}
	if _, err := cache.getOrDecode(layer, sha256.Sum256(layer.Bytes), dec, 2); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 {
		t.Fatal("registry generation did not invalidate latest entry")
	}
}

func TestLayerCacheWorkingSetExceedsCapacity(t *testing.T) {
	var calls atomic.Int64
	const name = "cache-working-set"
	codec.Register(name, countingLayerCodec{&calls, ""})
	codec.RegisterExt(name, name)
	fs := fstest.MapFS{}
	for i := 0; i < maxCachedLayers+1; i++ {
		fs[fmt.Sprintf("conf.d/base/%04d.%s", i, name)] = &fstest.MapFile{Data: []byte("value")}
	}
	m, err := New[map[string]any](context.Background(), WithFS(fs), WithTransform(func(map[string]any) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	for range 3 {
		calls.Store(0)
		if err := m.Reload(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("full reload decoded %d files; want only the uncached layer", got)
		}
	}
	// A vanished path releases its slot, and the formerly uncached layer is admitted.
	delete(fs, "conf.d/base/0000."+name)
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	if _, err := m.Plan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("vacated slot was not reused: %d decodes", got)
	}
}

type sizeOnlyCodec struct{}

func (sizeOnlyCodec) Decode(data []byte) (map[string]any, error) {
	return map[string]any{"size": len(data)}, nil
}

func TestLayerCacheSourceBudget(t *testing.T) {
	var cache layerCache
	load := func(path string, size int) *decodedLayer {
		t.Helper()
		l := scan.Layer{Path: path, Codec: "size", Bytes: make([]byte, size)}
		e, err := cache.getOrDecode(l, sha256.Sum256(l.Bytes), sizeOnlyCodec{}, 1)
		if err != nil || e.tree["size"] != size {
			t.Fatalf("load: %v, %v", e, err)
		}
		if cache.sourceBytes > maxCachedSourceBytes {
			t.Fatal("source-byte budget exceeded")
		}
		return e
	}
	load("first", maxCachedSourceBytes/2)
	load("second", maxCachedSourceBytes/2)
	load("overflow", 1)
	if len(cache.entries) != 2 || cache.sourceBytes != maxCachedSourceBytes {
		t.Fatal("budget did not limit admission")
	}
	// Growing an existing entry must release its obsolete cached version.
	load("first", maxCachedSourceBytes+1)
	if len(cache.entries) != 1 || cache.sourceBytes != maxCachedSourceBytes/2 {
		t.Fatal("oversized replacement retained old cache data")
	}
	load("third", 1)
	cache.retain(nil)
	if len(cache.entries) != 0 || cache.sourceBytes != 0 {
		t.Fatal("removed paths retained budget")
	}
}

func TestInputFingerprint_CacheCapacityBoundary(t *testing.T) {
	for _, n := range []int{maxCachedLayers, maxCachedLayers + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var calls atomic.Int64
			name := fmt.Sprintf("capacity-boundary-%d", n)
			codec.Register(name, countingLayerCodec{&calls, ""})
			codec.RegisterExt(name, name)
			fs := fstest.MapFS{}
			for i := 0; i < n; i++ {
				fs[fmt.Sprintf("conf.d/base/%04d.%s", i, name)] = &fstest.MapFile{Data: []byte("value")}
			}
			m, err := New[map[string]any](context.Background(), WithFS(fs))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close() })
			calls.Store(0)
			if err := m.Reload(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != 0 {
				t.Fatalf("unchanged reload of %d layers decoded %d files", n, got)
			}
		})
	}
}

func TestInputFingerprintAdvancesWithoutPublishingAnEqualValue(t *testing.T) {
	ctx := context.Background()
	const file = "conf.d/base/config.yaml"
	files := fstest.MapFS{file: {Data: []byte("name: example\n")}}
	m, err := New[fingerprintConfig](ctx, WithFS(files))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before, initial := m.Snapshot(), m.acceptedInputFingerprint
	var callbacks int
	Subscribe(m, func(c *fingerprintConfig) *string { return &c.Name }, func(_, _ *string) { callbacks++ }, WithEqual(func(_, _ *string) bool { return false }))
	files[file] = &fstest.MapFile{Data: []byte("name: example  # comment only\n")}
	for range 2 {
		if err := m.Reload(ctx); err != nil {
			t.Fatal(err)
		}
		if m.Snapshot() != before || callbacks != 0 {
			t.Fatal("published a formatting-only edit")
		}
		if m.acceptedInputFingerprint == initial || m.acceptedInputFingerprint == ([32]byte{}) {
			t.Fatal("input fingerprint did not advance")
		}
	}
}
