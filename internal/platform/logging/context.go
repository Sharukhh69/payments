package logging

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

type ctxKey struct{}

// With returns a derived context with attrs attached so any slog.*Context
// call using this context automatically includes them.
func With(ctx context.Context, attrs ...slog.Attr) context.Context {
	if len(attrs) == 0 {
		return ctx
	}
	existing, _ := ctx.Value(ctxKey{}).([]slog.Attr)
	combined := make([]slog.Attr, 0, len(existing)+len(attrs))
	combined = append(combined, existing...)
	combined = append(combined, attrs...)
	return context.WithValue(ctx, ctxKey{}, combined)
}

type contextHandler struct {
	next slog.Handler
}

func (h *contextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// TraceAttrs extracts trace_id and span_id attributes from ctx when a valid
// OpenTelemetry span context is present.
func TraceAttrs(ctx context.Context) []slog.Attr {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return nil
	}
	return []slog.Attr{
		slog.String("trace_id", sc.TraceID().String()),
		slog.String("span_id", sc.SpanID().String()),
	}
}

func (h *contextHandler) Handle(ctx context.Context, r slog.Record) error {
	traceAttrs := TraceAttrs(ctx)
	ctxAttrs, _ := ctx.Value(ctxKey{}).([]slog.Attr)
	if len(ctxAttrs) > 0 || len(traceAttrs) > 0 {
		r = r.Clone()
		if len(ctxAttrs) > 0 {
			r.AddAttrs(ctxAttrs...)
		}
		if len(traceAttrs) > 0 {
			r.AddAttrs(traceAttrs...)
		}
	}
	return h.next.Handle(ctx, r)
}

func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{next: h.next.WithAttrs(attrs)}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{next: h.next.WithGroup(name)}
}
