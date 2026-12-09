// Package obs defines the dependency-free tracing surface behind fastconf.Tracer
// and the per-call context used to bound observer callbacks.
package obs

import (
	"context"
	"time"
)

// Tracer is a minimal dependency-free tracing surface.
type Tracer interface {
	Start(ctx context.Context, name string) (context.Context, Span)
}

// Span is the minimal span surface Tracer implementations return.
type Span interface {
	End()
	RecordError(err error)
	SetAttribute(key string, value any)
}

// NoopTracer creates spans that do not record telemetry.
type NoopTracer struct{}

func (NoopTracer) Start(ctx context.Context, _ string) (context.Context, Span) {
	return ctx, NoopSpan{}
}

// NoopSpan discards span operations.
type NoopSpan struct{}

func (NoopSpan) End()                         {}
func (NoopSpan) RecordError(_ error)          {}
func (NoopSpan) SetAttribute(_ string, _ any) {}

// StartSpan isolates application-owned tracing from configuration work.
func StartSpan(ctx context.Context, tracer Tracer, name string) (spanCtx context.Context, span Span) {
	spanCtx, span = ctx, NoopSpan{}
	defer discardTelemetryPanic()
	if tracer == nil {
		return spanCtx, span
	}
	if _, noop := tracer.(NoopTracer); noop {
		return spanCtx, span
	}
	c, sp := tracer.Start(ctx, name)
	if c != nil {
		spanCtx = c
	}
	if sp != nil {
		span = guardedSpan{next: sp}
	}
	return spanCtx, span
}

type guardedSpan struct{ next Span }

func (s guardedSpan) End() {
	defer discardTelemetryPanic()
	s.next.End()
}

func (s guardedSpan) RecordError(err error) {
	defer discardTelemetryPanic()
	s.next.RecordError(err)
}

func (s guardedSpan) SetAttribute(key string, value any) {
	defer discardTelemetryPanic()
	s.next.SetAttribute(key, value)
}

// ObserverContext bounds one observer callback:
// it adds a per-call deadline unless timeout is negative. The parent
// remains cancelable even when the per-call deadline is disabled.
func ObserverContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout < 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, timeout)
}
