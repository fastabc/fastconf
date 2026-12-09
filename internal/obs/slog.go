package obs

import (
	"context"
	"log/slog"
)

// GuardLogger keeps an application-owned telemetry sink outside the success
// boundary of configuration operations. Never report a sink panic back through
// the same handler. The caller remains responsible for monitoring its sink.
func GuardLogger(log *slog.Logger) *slog.Logger {
	return slog.New(guardedHandler{next: log.Handler()})
}

type guardedHandler struct{ next slog.Handler }

func (h guardedHandler) Enabled(ctx context.Context, level slog.Level) (enabled bool) {
	defer discardTelemetryPanic()
	return h.next.Enabled(ctx, level)
}

func (h guardedHandler) Handle(ctx context.Context, record slog.Record) error {
	defer discardTelemetryPanic()
	return h.next.Handle(ctx, record)
}

func (h guardedHandler) WithAttrs(attrs []slog.Attr) (out slog.Handler) {
	out = h
	defer discardTelemetryPanic()
	return guardedHandler{next: h.next.WithAttrs(attrs)}
}

func (h guardedHandler) WithGroup(name string) (out slog.Handler) {
	out = h
	defer discardTelemetryPanic()
	return guardedHandler{next: h.next.WithGroup(name)}
}

func discardTelemetryPanic() { _ = recover() }
