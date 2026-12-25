package otel

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/observe"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// MetricsSink records observe.MetricsSink calls as OpenTelemetry metrics:
//
//	fastconf.reloads           Int64Counter      {reload}  trigger, result
//	fastconf.reload.duration   Float64Histogram  s         trigger, result
//	fastconf.stage.duration    Float64Histogram  s         stage, trigger, result
//	fastconf.state.generation  Int64Gauge        1
//	fastconf.layers            Int64Gauge        {layer}
//	fastconf.provider.errors   Int64Counter      {error}   provider
//	fastconf.events.dropped    Int64Counter      {event}   provider
//
// result is "ok" or "error". Every attribute takes a bounded set of values.
type MetricsSink struct {
	reloads      metric.Int64Counter
	reloadDur    metric.Float64Histogram
	stageDur     metric.Float64Histogram
	generation   metric.Int64Gauge
	layers       metric.Int64Gauge
	providerErrs metric.Int64Counter
	dropped      metric.Int64Counter
}

var _ observe.MetricsSink = (*MetricsSink)(nil)

// Bucket boundaries in seconds, matching the Prometheus satellite.
var (
	reloadBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	stageBuckets  = []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5}
)

// NewMetricsSink creates the instruments on meter. Pass the meter of the
// application's MeterProvider, for example
// otel.GetMeterProvider().Meter("github.com/fastabc/fastconf").
func NewMetricsSink(meter metric.Meter) (*MetricsSink, error) {
	if meter == nil {
		return nil, errors.New("fastconf/otel: nil meter")
	}
	var s MetricsSink
	var errs [7]error
	s.reloads, errs[0] = meter.Int64Counter("fastconf.reloads",
		metric.WithUnit("{reload}"), metric.WithDescription("Reloads by trigger and result."))
	s.reloadDur, errs[1] = meter.Float64Histogram("fastconf.reload.duration",
		metric.WithUnit("s"), metric.WithDescription("Wall-clock time of a reload pipeline."),
		metric.WithExplicitBucketBoundaries(reloadBuckets...))
	s.stageDur, errs[2] = meter.Float64Histogram("fastconf.stage.duration",
		metric.WithUnit("s"), metric.WithDescription("Reload pipeline latency by stage."),
		metric.WithExplicitBucketBoundaries(stageBuckets...))
	s.generation, errs[3] = meter.Int64Gauge("fastconf.state.generation",
		metric.WithUnit("1"), metric.WithDescription("Generation of the published state."))
	s.layers, errs[4] = meter.Int64Gauge("fastconf.layers",
		metric.WithUnit("{layer}"), metric.WithDescription("Layers in the most recent commit."))
	s.providerErrs, errs[5] = meter.Int64Counter("fastconf.provider.errors",
		metric.WithUnit("{error}"), metric.WithDescription("Provider watch and notifier failures by provider."))
	s.dropped, errs[6] = meter.Int64Counter("fastconf.events.dropped",
		metric.WithUnit("{event}"), metric.WithDescription("Provider events dropped because the reload queue was full."))
	if err := errors.Join(errs[:]...); err != nil {
		return nil, err
	}
	return &s, nil
}

// NewMetricsObserver returns observe.Metrics over a new MetricsSink; register
// it with fastconf.WithObserver.
func NewMetricsObserver(meter metric.Meter) (fastconf.Observer, error) {
	sink, err := NewMetricsSink(meter)
	if err != nil {
		return nil, err
	}
	return observe.Metrics(sink), nil
}

func result(ok bool) attribute.KeyValue {
	if ok {
		return attribute.String("result", "ok")
	}
	return attribute.String("result", "error")
}

// ReloadFinished implements observe.MetricsSink.
func (s *MetricsSink) ReloadFinished(trigger string, dur time.Duration, ok bool) {
	attrs := metric.WithAttributes(attribute.String("trigger", trigger), result(ok))
	s.reloads.Add(context.Background(), 1, attrs)
	s.reloadDur.Record(context.Background(), dur.Seconds(), attrs)
}

// StageDuration implements observe.MetricsSink.
func (s *MetricsSink) StageDuration(stage, trigger string, dur time.Duration, ok bool) {
	s.stageDur.Record(context.Background(), dur.Seconds(), metric.WithAttributes(
		attribute.String("stage", stage), attribute.String("trigger", trigger), result(ok)))
}

// StateGeneration saturates at the largest value the signed gauge can record.
func (s *MetricsSink) StateGeneration(gen uint64) {
	s.generation.Record(context.Background(), int64(min(gen, math.MaxInt64)))
}

// LayersTotal implements observe.MetricsSink.
func (s *MetricsSink) LayersTotal(n int) {
	s.layers.Record(context.Background(), int64(n))
}

// ProviderError implements observe.MetricsSink.
func (s *MetricsSink) ProviderError(provider string) {
	s.providerErrs.Add(context.Background(), 1, metric.WithAttributes(attribute.String("provider", provider)))
}

// EventDropped implements observe.MetricsSink.
func (s *MetricsSink) EventDropped(provider string) {
	s.dropped.Add(context.Background(), 1, metric.WithAttributes(attribute.String("provider", provider)))
}
