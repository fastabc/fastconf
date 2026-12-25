package otel_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"testing/fstest"

	"github.com/fastabc/fastconf"
	fcotel "github.com/fastabc/fastconf/observability/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func collectMetrics(t *testing.T, reader *sdkmetric.ManualReader) map[string]metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	out := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m
		}
	}
	return out
}

func attrSet(kv ...attribute.KeyValue) attribute.Set { return attribute.NewSet(kv...) }

func sumByAttrs(t *testing.T, m metricdata.Metrics) map[attribute.Set]int64 {
	t.Helper()
	sum, ok := m.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("%s data = %T, want Sum[int64]", m.Name, m.Data)
	}
	out := map[attribute.Set]int64{}
	for _, dp := range sum.DataPoints {
		out[dp.Attributes] = dp.Value
	}
	return out
}

func TestMetricsObserverRecordsReloads(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	obs, err := fcotel.NewMetricsObserver(mp.Meter("fastconf-test"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := fastconf.New[map[string]any](context.Background(),
		fastconf.WithFS(fstest.MapFS{
			"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("a: 1\n")},
		}),
		fastconf.WithObserver(obs),
		fastconf.WithValidator(func(c *map[string]any) error {
			if (*c)["a"] == "bad" {
				return errors.New("a must not be bad")
			}
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"a": 2})); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"a": "bad"})); err == nil {
		t.Fatal("Reload with an invalid override succeeded")
	}
	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{"a": 3})); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	got := collectMetrics(t, reader)
	wantUnits := map[string]string{
		"fastconf.reloads":          "{reload}",
		"fastconf.reload.duration":  "s",
		"fastconf.stage.duration":   "s",
		"fastconf.state.generation": "1",
		"fastconf.layers":           "{layer}",
	}
	for name, unit := range wantUnits {
		m, ok := got[name]
		if !ok {
			t.Fatalf("metric %s not recorded; got %v", name, got)
		}
		if m.Unit != unit {
			t.Errorf("%s unit = %q, want %q", name, m.Unit, unit)
		}
	}

	reloads := sumByAttrs(t, got["fastconf.reloads"])
	okManual := attrSet(attribute.String("result", "ok"), attribute.String("trigger", "manual"))
	if reloads[okManual] != 2 {
		t.Errorf("manual ok reloads = %d, want 2 (all: %v)", reloads[okManual], reloads)
	}
	errManual := attrSet(attribute.String("result", "error"), attribute.String("trigger", "manual"))
	if reloads[errManual] != 1 {
		t.Errorf("manual error reloads = %d, want 1 (all: %v)", reloads[errManual], reloads)
	}
	okInitial := attrSet(attribute.String("result", "ok"), attribute.String("trigger", "initial"))
	if reloads[okInitial] != 1 {
		t.Errorf("initial ok reloads = %d, want 1 (all: %v)", reloads[okInitial], reloads)
	}

	hist, ok := got["fastconf.reload.duration"].Data.(metricdata.Histogram[float64])
	if !ok {
		t.Fatalf("reload.duration data = %T", got["fastconf.reload.duration"].Data)
	}
	var count uint64
	for _, dp := range hist.DataPoints {
		count += dp.Count
	}
	if count != 4 {
		t.Errorf("reload.duration samples = %d, want 4", count)
	}

	stages, ok := got["fastconf.stage.duration"].Data.(metricdata.Histogram[float64])
	if !ok || len(stages.DataPoints) == 0 {
		t.Fatalf("stage.duration data = %#v", got["fastconf.stage.duration"].Data)
	}
	if _, ok := stages.DataPoints[0].Attributes.Value("stage"); !ok {
		t.Errorf("stage.duration point lacks stage attribute: %v", stages.DataPoints[0].Attributes)
	}

	gen, ok := got["fastconf.state.generation"].Data.(metricdata.Gauge[int64])
	if !ok || len(gen.DataPoints) != 1 {
		t.Fatalf("state.generation data = %#v", got["fastconf.state.generation"].Data)
	}
	if want := int64(mgr.Snapshot().Generation()); gen.DataPoints[0].Value != want {
		t.Errorf("state.generation = %d, want %d", gen.DataPoints[0].Value, want)
	}
}

func TestMetricsSinkProviderCounters(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	sink, err := fcotel.NewMetricsSink(mp.Meter("fastconf-test"))
	if err != nil {
		t.Fatal(err)
	}
	sink.ProviderError("consul")
	sink.ProviderError("consul")
	sink.EventDropped("vault")
	sink.LayersTotal(4)

	got := collectMetrics(t, reader)
	if v := sumByAttrs(t, got["fastconf.provider.errors"])[attrSet(attribute.String("provider", "consul"))]; v != 2 {
		t.Errorf("provider.errors{consul} = %d, want 2", v)
	}
	if v := sumByAttrs(t, got["fastconf.events.dropped"])[attrSet(attribute.String("provider", "vault"))]; v != 1 {
		t.Errorf("events.dropped{vault} = %d, want 1", v)
	}
	layers, ok := got["fastconf.layers"].Data.(metricdata.Gauge[int64])
	if !ok || len(layers.DataPoints) != 1 || layers.DataPoints[0].Value != 4 {
		t.Errorf("layers = %#v, want 4", got["fastconf.layers"].Data)
	}
}

func TestNewMetricsSinkRejectsNilMeter(t *testing.T) {
	if _, err := fcotel.NewMetricsSink(nil); err == nil {
		t.Fatal("NewMetricsSink(nil) succeeded")
	}
	if _, err := fcotel.NewMetricsObserver(nil); err == nil {
		t.Fatal("NewMetricsObserver(nil) succeeded")
	}
}

func TestMetricsSinkGenerationRange(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	sink, err := fcotel.NewMetricsSink(mp.Meter("generation-range"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		generation uint64
		want       int64
	}{
		{0, 0},
		{math.MaxInt64, math.MaxInt64},
		{math.MaxInt64 + 1, math.MaxInt64},
		{math.MaxUint64, math.MaxInt64},
	} {
		sink.StateGeneration(tc.generation)
		m := collectMetrics(t, reader)["fastconf.state.generation"]
		gauge, ok := m.Data.(metricdata.Gauge[int64])
		if !ok || len(gauge.DataPoints) != 1 || gauge.DataPoints[0].Value != tc.want {
			t.Fatalf("generation %d: got %#v, want %d", tc.generation, m.Data, tc.want)
		}
	}
}

type rejectingHistogramMeter struct {
	metric.Meter
	err error
}

func (m rejectingHistogramMeter) Float64Histogram(string, ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return nil, m.err
}

func TestMetricsConstructorsPropagateInstrumentError(t *testing.T) {
	want := errors.New("histogram creation rejected")
	m := rejectingHistogramMeter{Meter: noop.NewMeterProvider().Meter("reject"), err: want}
	if sink, err := fcotel.NewMetricsSink(m); sink != nil || !errors.Is(err, want) {
		t.Fatalf("sink = %v, error = %v", sink, err)
	}
	if observer, err := fcotel.NewMetricsObserver(m); observer != nil || !errors.Is(err, want) {
		t.Fatalf("observer = %v, error = %v", observer, err)
	}
}
