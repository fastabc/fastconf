package fastconf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/coalesce"
	"github.com/fastabc/fastconf/internal/scan"
	"github.com/fastabc/fastconf/policy"
	"github.com/fastabc/fastconf/providers/source"
)

// TestWithWatch_FieldOverrides exercises the Watch fields and the
// override rule — non-zero timings win over the Profile preset.
func TestWithWatch_FieldOverrides(t *testing.T) {
	t.Run("Watch enables file watching", func(t *testing.T) {
		got := applyOpts(WithWatch(Watch{}))
		if !got.fileWatch {
			t.Error("Watch flag not set")
		}
	})
	t.Run("Paths appends WatchPaths", func(t *testing.T) {
		got := applyOpts(WithWatch(Watch{Paths: []string{"/etc/foo", "/etc/bar"}}))
		if len(got.watchPaths) != 2 {
			t.Errorf("WatchPaths=%v", got.watchPaths)
		}
	})
	t.Run("Profile applies, per-field timings override", func(t *testing.T) {
		got := applyOpts(WithWatch(Watch{Profile: ProfileLocalDev, Quiet: 25 * time.Millisecond}))
		if got.coalesceWindows.Quiet != 25*time.Millisecond {
			t.Errorf("per-field Quiet override lost: %v", got.coalesceWindows.Quiet)
		}
		if got.coalesceWindows.MaxLag != coalesce.ProfileLocalDev.Apply().MaxLag {
			t.Errorf("profile MaxLag not applied: %v", got.coalesceWindows.MaxLag)
		}
	})
	t.Run("No WithWatch leaves the watcher disabled", func(t *testing.T) {
		if got := applyOpts(); got.fileWatch {
			t.Error("watcher enabled without WithWatch")
		}
	})
}

// TestWithProfile_InvalidMatchNamesField proves the
// startup-time validator wraps invalid expressions with "WithProfile.Match"
// so failures point users at the option field.
func TestWithProfile_InvalidMatchNamesField(t *testing.T) {
	_, err := New[struct{}](context.Background(),
		WithFS(fstest.MapFS{
			"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("{}\n")},
		}),
		WithDir("conf.d"),
		WithProfile(Profile{Match: "prod & ("}),
	)
	if err == nil {
		t.Fatal("expected expression error")
	}
	if !errors.Is(err, ErrFastConf) {
		t.Errorf("want ErrFastConf, got %v", err)
	}
	if errors.Is(err, ErrDecode) {
		t.Errorf("profile expression syntax must not classify as ErrDecode: %v", err)
	}
	if !strings.Contains(err.Error(), "WithProfile.Match") {
		t.Errorf("error must point at option field: %v", err)
	}
}

func TestEnumOptions_RejectInvalidValuesBeforeLoading(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  Option
	}{
		{"WithUnknownFields/3", WithUnknownFields(UnknownFields(3))},
		{"WithUnknownFields/255", WithUnknownFields(UnknownFields(255))},
		{"WithProvenance/3", WithProvenance(ProvenanceLevel(3))},
		{"WithProvenance/255", WithProvenance(ProvenanceLevel(255))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, constructor := range []string{"Load", "New"} {
				t.Run(constructor, func(t *testing.T) {
					opts := []Option{WithFS(fstest.MapFS{}), tc.opt}
					var err error
					if constructor == "Load" {
						_, err = Load[struct{}](context.Background(), opts...)
					} else {
						var m *Manager[struct{}]
						m, err = New[struct{}](context.Background(), opts...)
						if m != nil {
							_ = m.Close()
						}
					}
					optionName, _, _ := strings.Cut(tc.name, "/")
					if !errors.Is(err, ErrFastConf) || errors.Is(err, ErrNoSources) || !strings.Contains(err.Error(), optionName) {
						t.Fatalf("invalid option must fail before discovery: %v", err)
					}
				})
			}
		})
	}
}

// Option errors are returned, not logged: the caller already handles the
// returned error, so a log line would report it twice.
func TestOptionErrorsAreReturnedNotLogged(t *testing.T) {
	var logs bytes.Buffer
	_, err := New[struct{}](context.Background(), WithFS(fstest.MapFS{}),
		WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		WithUnknownFields(UnknownFields(9)), WithProvenance(ProvenanceLevel(9)))
	for _, want := range []string{"WithUnknownFields", "WithProvenance"} {
		if !strings.Contains(fmt.Sprint(err), want) {
			t.Fatalf("New = %v; want an error naming %s", err, want)
		}
	}
	if logs.Len() != 0 {
		t.Fatalf("option errors were logged:\n%s", logs.String())
	}
}

// applyOpts collects the supplied options against a fresh options
// so individual fields can be asserted without running the full Manager
// pipeline.
func applyOpts(opts ...Option) *options {
	o := &options{}
	for _, fn := range opts {
		fn(o)
	}
	return o
}

func TestWithAxes_PriorityWinsOverFileCount(t *testing.T) {
	for _, tc := range []struct {
		name string
		axes []Axis
	}{
		{"ascending", []Axis{{Dir: "region", Env: "AXIS_REGION", Priority: 0}, {Dir: "tier", Env: "AXIS_TIER", Priority: 1}}},
		{"reversed", []Axis{{Dir: "tier", Env: "AXIS_TIER", Priority: 1}, {Dir: "region", Env: "AXIS_REGION", Priority: 0}}},
		{"equal preserves declaration", []Axis{{Dir: "region", Env: "AXIS_REGION", Priority: 1}, {Dir: "tier", Env: "AXIS_TIER", Priority: 1}}},
		{"arbitrary ranks", []Axis{{Dir: "tier", Env: "AXIS_TIER", Priority: 4500}, {Dir: "region", Env: "AXIS_REGION", Priority: -10000}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AXIS_REGION", "eu")
			t.Setenv("AXIS_TIER", "gold")
			fs := fstest.MapFS{
				"conf.d/base/00.yaml":      &fstest.MapFile{Data: []byte("k: base")},
				"conf.d/region/eu/10.yaml": &fstest.MapFile{Data: []byte("k: region-10")},
				"conf.d/region/eu/20.yaml": &fstest.MapFile{Data: []byte("k: region-20")},
				"conf.d/region/eu/30.yaml": &fstest.MapFile{Data: []byte("k: region-30")},
				"conf.d/tier/gold/10.yaml": &fstest.MapFile{Data: []byte("k: tier-10")},
			}
			m, err := New[map[string]any](context.Background(), WithFS(fs), WithAxes(tc.axes...))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = m.Close() }()
			if got := (*m.Get())["k"]; got != "tier-10" {
				t.Fatalf("winner = %v", got)
			}
			for _, src := range m.Snapshot().Sources() {
				if src.Priority >= 7000 {
					t.Fatalf("file escaped its band: %+v", src)
				}
			}
		})
	}
}

func TestWithAxes_RejectsBandOverflow(t *testing.T) {
	t.Setenv("AXIS_VALUE", "selected")
	axes := make([]Axis, 40)
	fs := fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("k: base")}}
	for i := range axes {
		axes[i] = Axis{Dir: fmt.Sprintf("axis%02d", i), Env: "AXIS_VALUE", Priority: i}
	}
	for i := range 100 {
		fs[fmt.Sprintf("conf.d/axis39/selected/%03d.yaml", i)] = &fstest.MapFile{Data: []byte("k: axis")}
	}
	m, err := New[map[string]any](context.Background(), WithFS(fs), WithAxes(axes...))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	sources := m.Snapshot().Sources()
	if got := sources[len(sources)-1].Priority; got != 6999 {
		t.Fatalf("last file priority = %d, want 6999", got)
	}
	_, err = New[map[string]any](context.Background(), WithFS(fs), WithAxes(axes...), WithAxes(Axis{Dir: "overflow"}))
	if !errors.Is(err, ErrFastConf) || !strings.Contains(err.Error(), "WithAxes") {
		t.Fatalf("want fatal WithAxes overflow, got %v", err)
	}
}

func TestWithHistory_RejectsNegativeCapacity(t *testing.T) {
	// Reusing the same option must report the same error on every call.
	opt := WithHistory(-1)
	for range 2 {
		_, err := New[map[string]any](context.Background(), opt)
		if !errors.Is(err, ErrFastConf) || !strings.Contains(err.Error(), "WithHistory") {
			t.Fatalf("want WithHistory error, got %v", err)
		}
	}
}

type fixedGen struct {
	prio int
	body string
}

func (fixedGen) Name() string { return "fixed" }

func (g fixedGen) Generate(context.Context) ([]contracts.RawLayer, error) {
	return []contracts.RawLayer{{Name: "g", Codec: "yaml", Data: []byte(g.body), Priority: g.prio}}, nil
}

// Priorities order layers only within their class: no provider or generator
// priority crosses the file < generator < provider < override boundaries.
func TestPriority_DoesNotCrossLayerClasses(t *testing.T) {
	fs := fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("v: file\n")}}
	type cfg struct {
		V string `json:"v"`
	}
	for _, tc := range []struct {
		name string
		opts []Option
		want string
	}{
		{"huge provider below override", []Option{
			WithProvider(source.NewBytes("p", "yaml", []byte("v: provider\n")).WithPriority(1 << 40)),
		}, "override"},
		{"negative generator above file", []Option{
			WithGenerator(fixedGen{prio: -1 << 40, body: "v: gen\n"}),
		}, "override"},
		{"negative provider above huge generator", []Option{
			WithGenerator(fixedGen{prio: math.MaxInt, body: "v: gen\n"}),
			WithProvider(source.NewBytes("p", "yaml", []byte("v: provider\n")).WithPriority(math.MinInt)),
		}, "provider"},
		{"negative generator above file without override", []Option{
			WithGenerator(fixedGen{prio: -1 << 40, body: "v: gen\n"}),
		}, "gen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, err := New[cfg](context.Background(), append([]Option{WithFS(fs)}, tc.opts...)...)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = mgr.Close() }()
			if tc.want == "override" {
				if err := mgr.Reload(context.Background(), WithOverride(map[string]any{"v": "override"})); err != nil {
					t.Fatal(err)
				}
			}
			if got := mgr.Get().V; got != tc.want {
				t.Fatalf("v = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNilOptionsIgnored(t *testing.T) {
	fsys := fstest.MapFS{"conf.d/base/a.yaml": {Data: []byte("a: 1\n")}}
	m, err := New[runtimeConfig](context.Background(), WithFS(fsys), nil)
	if err != nil {
		t.Fatalf("New with nil Option: %v", err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Reload(context.Background(), nil, WithReason("x")); err != nil {
		t.Fatalf("Reload with nil ReloadOption: %v", err)
	}
	if got := m.Get().A; got != 1 {
		t.Fatalf("A = %d, want 1", got)
	}
	st, err := Load[runtimeConfig](context.Background(), nil, WithFS(fsys))
	if err != nil || st.Value().A != 1 {
		t.Fatalf("Load with nil Option: %v, %v", st, err)
	}
}

func TestMismatchedValidatorFailsConstruction(t *testing.T) {
	type other struct{ X int }
	assertMismatchedOption(t, WithValidator(func(*other) error { return nil }))
}

func TestMismatchedPolicyFailsConstruction(t *testing.T) {
	type other struct{ X int }
	pol, err := policy.NewFunc[other]("test", func(context.Context, policy.Input[other]) ([]policy.Violation, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	assertMismatchedOption(t, WithPolicy(pol))
}

func assertMismatchedOption(t *testing.T, opt Option) {
	t.Helper()
	// No source is required: mismatches must fail before provider loading.
	for _, construct := range []func() error{
		func() error {
			m, err := New[runtimeConfig](context.Background(), opt)
			if m != nil {
				_ = m.Close()
			}
			return err
		},
		func() error { _, err := Load[runtimeConfig](context.Background(), opt); return err },
	} {
		err := construct()
		if !errors.Is(err, ErrFastConf) {
			t.Fatalf("err = %v, want ErrFastConf", err)
		}
		for _, want := range []string{"other", "runtimeConfig"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err %q missing %q", err, want)
			}
		}
	}
}

func TestWithAxes_CopiesEveryField(t *testing.T) {
	var o options
	WithAxes(Axis{Dir: "region", Env: "FC_REGION", Priority: 7, FromHostname: true})(&o)
	want := scan.AxisSpec{Dir: "region", Env: "FC_REGION", Priority: 7, FromHostname: true}
	if len(o.axes) != 1 || o.axes[0] != want {
		t.Fatalf("axes = %+v, want [%+v]", o.axes, want)
	}
	// Guard against a field added to Axis but not to AxisSpec (or vice versa).
	if a, s := reflect.TypeFor[Axis]().NumField(), reflect.TypeFor[scan.AxisSpec]().NumField(); a != s {
		t.Fatalf("Axis has %d fields, scan.AxisSpec has %d", a, s)
	}
}

func TestWithoutDirDiscovery(t *testing.T) {
	type config struct {
		Name string `json:"name"`
	}
	opts := []Option{WithFS(fstest.MapFS{
		"conf.d/base/00-default.json": &fstest.MapFile{Data: []byte(`{"name":"discovered"}`)},
	}), WithDir("conf.d")}
	normal, err := Load[config](t.Context(), opts...)
	if err != nil || normal.Value().Name != "discovered" {
		t.Fatalf("default discovery: %+v %v", normal, err)
	}
	opts = append(opts, WithoutDirDiscovery())
	if _, err := Load[config](t.Context(), opts...); !errors.Is(err, ErrNoSources) {
		t.Fatalf("expected ErrNoSources, got %v", err)
	}
	opts = append(opts, WithProvider(source.NewBytes("trusted", "json", []byte(`{"name":"explicit"}`))))
	m, err := New[config](t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if got := m.Get().Name; got != "explicit" {
		t.Fatalf("name=%q", got)
	}
	o := m.opts
	o.watchPaths = []string{"test-explicit"}
	paths := staticWatchPaths(&o)
	if len(paths) != 1 || paths[0] != normalizeWatchPath("test-explicit") {
		t.Fatalf("static watches: %v", paths)
	}
}
