package fastconf

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/internal/scan"
	"github.com/fastabc/fastconf/internal/secret"
)

// BenchmarkGetWarmState measures Get() against a manager whose State[T]
// has been populated by an initial reload — the canonical hot-path
// shape (single atomic.Pointer.Load + struct-pointer return).
func BenchmarkGetWarmState(b *testing.B) {
	mgr := newRuntimeManager(b)
	b.ReportAllocs()
	b.ResetTimer()
	var sink *runtimeConfig
	for i := 0; i < b.N; i++ {
		sink = mgr.Get()
	}
	_ = sink
}

func BenchmarkReloadNoop(b *testing.B) {
	mgr := newRuntimeManager(b)
	ctx := context.Background()
	generation := mgr.Snapshot().Generation()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := mgr.Reload(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if mgr.Snapshot().Generation() != generation {
		b.Fatal("no-op reload published a state")
	}
}

func BenchmarkReloadCommitSmall(b *testing.B) {
	mgr := newRuntimeManager(b)
	ctx := context.Background()
	generation := mgr.Snapshot().Generation()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := mgr.Reload(ctx, WithOverride(map[string]any{
			"a": 2 + i%2, // alternate so every reload publishes a new State
		})); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if got := mgr.Snapshot().Generation(); got != generation+uint64(b.N) {
		b.Fatalf("committed %d generations, want %d", got-generation, b.N)
	}
}

func BenchmarkReloadCommitYAML(b *testing.B) {
	mgr, err := New[struct {
		Value int `yaml:"value" json:"value"`
	}](context.Background(), WithDecodeFormat(YAML), WithFS(fstest.MapFS{
		"conf.d/base/config.yaml": {Data: []byte("value: 0\n")},
	}))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	generation := mgr.Snapshot().Generation()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := mgr.Reload(context.Background(), WithOverride(map[string]any{"value": 1 + i%2})); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if got := mgr.Snapshot().Generation(); got != generation+uint64(b.N) {
		b.Fatalf("committed %d generations, want %d", got-generation, b.N)
	}
}

func BenchmarkReloadDocument(b *testing.B) {
	for _, size := range []int{4 << 10, 64 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			doc := []byte(`{"payload":"` + strings.Repeat("x", size-len(`{"payload":""}`)) + `"}`)
			m, err := New[struct {
				Payload string `json:"payload"`
			}](context.Background(), WithFS(fstest.MapFS{
				"conf.d/base/config.json": &fstest.MapFile{Data: doc},
			}))
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = m.Close() }()
			generation := m.Snapshot().Generation()
			b.SetBytes(int64(len(doc)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := m.Reload(context.Background()); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if m.Snapshot().Generation() != generation {
				b.Fatal("unchanged document published a state")
			}
		})
	}
}

// BenchmarkSubscribeContention exercises the RWMutex path: 100 quiet
// subscribers (read side) compete with frequent Subscribe/cancel churn
// (write side) under continuous reload. The read path should run in
// parallel with itself, which this benchmark surfaces.
func BenchmarkSubscribeContention(b *testing.B) {
	const subscriberCount = 100
	mgr := newRuntimeManager(b)
	var dummyA int
	for range subscriberCount {
		Subscribe(mgr,
			func(c *runtimeConfig) *int { return &c.A },
			func(_, next *int) {
				if next != nil {
					dummyA += *next
				}
			},
		)
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// One churning Subscribe+cancel pair on every reload exercises
		// the write side under read-path contention.
		cancel := Subscribe(mgr,
			func(c *runtimeConfig) *int { return &c.A },
			func(_, _ *int) {},
		)
		if err := mgr.Reload(ctx, WithOverride(map[string]any{
			"a": 2 + i%2,
		})); err != nil {
			b.Fatal(err)
		}
		cancel()
	}
	benchIntSink = dummyA
}

func BenchmarkReloadManySubscribers(b *testing.B) {
	for _, n := range []int{1, 10, 50} {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			mgr := newRuntimeManager(b)
			var sink int
			cancels := make([]func(), 0, n)
			for range n {
				cancels = append(cancels, Subscribe(mgr,
					func(c *runtimeConfig) *int { return &c.A },
					func(_, next *int) {
						if next != nil {
							sink += *next
						}
					},
				))
			}
			defer func() {
				for _, cancel := range cancels {
					cancel()
				}
			}()
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := mgr.Reload(ctx, WithOverride(map[string]any{
					"a": 2 + i%2,
				})); err != nil {
					b.Fatal(err)
				}
			}
			benchIntSink = sink
		})
	}
}

type benchTypedHooksWideCfg struct {
	D00 time.Duration `json:"d00"`
	D01 time.Duration `json:"d01"`
	D02 time.Duration `json:"d02"`
	D03 time.Duration `json:"d03"`
	D04 time.Duration `json:"d04"`
	D05 time.Duration `json:"d05"`
	D06 time.Duration `json:"d06"`
	D07 time.Duration `json:"d07"`
	D08 time.Duration `json:"d08"`
	D09 time.Duration `json:"d09"`
	D10 time.Duration `json:"d10"`
	D11 time.Duration `json:"d11"`
	D12 time.Duration `json:"d12"`
	D13 time.Duration `json:"d13"`
	D14 time.Duration `json:"d14"`
	D15 time.Duration `json:"d15"`
}

func BenchmarkTypedHooksWide(b *testing.B) {
	var src strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&src, "d%02d: 30s\n", i)
	}
	mgr, err := New[benchTypedHooksWideCfg](context.Background(),
		WithFS(fstest.MapFS{
			"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte(src.String())},
		}),
	)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := mgr.Reload(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

var (
	benchIntSink      int
	benchSettingsSink map[string]any
)

func BenchmarkStateMapCold(b *testing.B) {
	cfg := runtimeConfig{A: 1, B: "hello"}
	cfg.C.D = true
	cfg.C.E = "world"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		state := &State[runtimeConfig]{value: &cfg}
		benchSettingsSink = state.Map()
	}
}

// BenchmarkReloadCommitObserver includes delivery of every Committed event
// and its diff computation.
func BenchmarkReloadCommitObserver(b *testing.B) {
	delivered := make(chan struct{}, 1)
	mgr, err := New[runtimeConfig](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("a: 1\nb: hello\nc:\n  d: true\n  e: world\n")}}),
		WithObserver(observerFunc(func(_ context.Context, e Event) {
			if c, ok := e.(Committed); ok {
				_ = c.Diff()
				delivered <- struct{}{}
			}
		})),
	)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	// New emits the initial commit synchronously; leave room for measured commits.
	<-delivered
	generation := mgr.Snapshot().Generation()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := mgr.Reload(context.Background(), WithOverride(map[string]any{"a": 2 + i%2})); err != nil {
			b.Fatal(err)
		}
		<-delivered
	}
	b.StopTimer()
	if mgr.Snapshot().Generation() != generation+uint64(b.N) {
		b.Fatal("observer fixture skipped a commit")
	}
}

// Measure both the input shortcut and the full pipeline across cache capacity.
func BenchmarkReloadCacheBoundary(b *testing.B) {
	for _, n := range []int{512, 513} {
		for _, full := range []bool{false, true} {
			b.Run(fmt.Sprintf("layers=%d/full=%v", n, full), func(b *testing.B) {
				fs := fstest.MapFS{}
				for i := 0; i < n; i++ {
					fs[fmt.Sprintf("conf.d/base/%04d.yaml", i)] = &fstest.MapFile{Data: []byte(fmt.Sprintf("key%d: %d\n", i, i))}
				}
				opts := []Option{WithFS(fs)}
				if full {
					opts = append(opts, WithTransform(func(map[string]any) error { return nil }))
				}
				m, err := New[map[string]any](context.Background(), opts...)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() { _ = m.Close() })
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if err := m.Reload(context.Background()); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkRedactionPlan(b *testing.B) {
	type item struct {
		Name  string `json:"name"`
		Token string `json:"token" fc:"secret"`
	}
	type config struct {
		Items []item `json:"items"`
	}
	cfg := config{Items: make([]item, 256)}
	for i := range cfg.Items {
		cfg.Items[i] = item{"service", "canary"}
	}
	m, err := newManager[config](context.Background(), nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(m.lifetimeCancel)
	s := m.newState(&pipelineState[config]{target: &cfg}, [32]byte{}, 1, ReloadCause{})
	warm := s.Map()
	if warm["items"].([]any)[0].(map[string]any)["token"] != "***REDACTED***" {
		b.Fatal("fixture did not redact its secret")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s.Map()
	}
}

func BenchmarkRedactionPlanBuild(b *testing.B) {
	type config struct {
		Token string `fc:"secret"`
		Next  *config
	}
	for b.Loop() {
		secret.Compile(reflect.TypeFor[config](), nil).Apply(map[string]any{}, nil)
	}
}

func BenchmarkUnknownWarnDecode(b *testing.B) {
	for _, yaml := range []bool{false, true} {
		b.Run(fmt.Sprintf("YAML=%v", yaml), func(b *testing.B) {
			m := &Manager[runtimeConfig]{opts: options{unknownFields: UnknownWarn, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
			m.opts.yamlBridge = yaml
			p := &pipelineState[runtimeConfig]{merged: map[string]any{"unknown": "value", "a": 8080}}
			b.ReportAllocs()
			for b.Loop() {
				if err := runDecode(context.Background(), m.evalDeps(), p); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDiffDeep(b *testing.B) {
	build := func(value string) map[string]any {
		root := map[string]any{}
		for i := 0; i < 32; i++ {
			node := map[string]any{}
			root[fmt.Sprint(i)] = node
			for j := 1; j < 8; j++ {
				child := map[string]any{}
				node["child"] = child
				node = child
			}
			node["value"] = value
		}
		return root
	}
	a := build("before")
	for _, mode := range []string{"equal", "sparse", "dense"} {
		b.Run(mode, func(b *testing.B) {
			other := build("before")
			if mode == "dense" {
				other = build("after")
			}
			if mode == "sparse" {
				node := other["0"].(map[string]any)
				for j := 1; j < 8; j++ {
					node = node["child"].(map[string]any)
				}
				node["value"] = "after"
			}
			want := map[string]int{"equal": 0, "sparse": 1, "dense": 32}[mode]
			if got := len(diffMaps(nil, a, other)); got != want {
				b.Fatalf("fixture has %d differences, want %d", got, want)
			}
			b.ReportAllocs()
			for b.Loop() {
				diffMaps(nil, a, other)
			}
		})
	}
}

func BenchmarkSubscriberChurn(b *testing.B) {
	m := newRuntimeManager(b)
	for i := 0; i < 50; i++ {
		Subscribe(m, func(c *runtimeConfig) *int { return &c.A }, func(_, _ *int) {})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		cancel := Subscribe(m, func(c *runtimeConfig) *int { return &c.A }, func(_, _ *int) {})
		cancel()
	}
}

// One batch changes the same 256 KiB document 32 times. live-B measures
// retained cache data after GC, separately from allocation throughput.
func BenchmarkLayerCacheVersions(b *testing.B) {
	dec, err := codec.For("json")
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		var cache layerCache
		for version := 0; version < 32; version++ {
			data := []byte(fmt.Sprintf(`{"payload":%q,"version":%d}`, strings.Repeat("x", 256<<10), version))
			layer := scan.Layer{Path: "same.json", Codec: "json", Bytes: data}
			if _, err := cache.getOrDecode(layer, sha256.Sum256(data), dec, 0); err != nil {
				b.Fatal(err)
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)), "live-B")
		runtime.KeepAlive(&cache)
	}
}

// Alternating measures the explicit retention tradeoff: reverting to an older
// document decodes it again when only the latest successful version is cached.
func BenchmarkLayerCacheAlternating(b *testing.B) {
	dec, err := codec.For("json")
	if err != nil {
		b.Fatal(err)
	}
	layers := []scan.Layer{
		{Path: "same.json", Codec: "json", Bytes: []byte(fmt.Sprintf(`{"payload":%q,"version":0}`, strings.Repeat("x", 256<<10)))},
		{Path: "same.json", Codec: "json", Bytes: []byte(fmt.Sprintf(`{"payload":%q,"version":1}`, strings.Repeat("x", 256<<10)))},
	}
	sums := [][32]byte{sha256.Sum256(layers[0].Bytes), sha256.Sum256(layers[1].Bytes)}
	var cache layerCache
	for i, layer := range layers {
		if _, err := cache.getOrDecode(layer, sums[i], dec, 0); err != nil {
			b.Fatal(err)
		}
	}
	next := 0
	b.ReportAllocs()
	for b.Loop() {
		if _, err := cache.getOrDecode(layers[next], sums[next], dec, 0); err != nil {
			b.Fatal(err)
		}
		next ^= 1
	}
}
