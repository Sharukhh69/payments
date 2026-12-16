package telemetry

import (
	"context"

	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// NATSHeaderCarrier adapts nats.Header to propagation.TextMapCarrier.
type NATSHeaderCarrier nats.Header

func (c NATSHeaderCarrier) Get(key string) string {
	return nats.Header(c).Get(key)
}

func (c NATSHeaderCarrier) Set(key, value string) {
	nats.Header(c).Set(key, value)
}

func (c NATSHeaderCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}

// InjectNATS writes the active trace context from ctx into hdr.
func InjectNATS(ctx context.Context, hdr nats.Header) {
	if hdr == nil {
		return
	}
	otel.GetTextMapPropagator().Inject(ctx, NATSHeaderCarrier(hdr))
}

// ExtractNATS extracts trace context from hdr into a derived context.
func ExtractNATS(ctx context.Context, hdr nats.Header) context.Context {
	if len(hdr) == 0 {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, NATSHeaderCarrier(hdr))
}

// TraceParentFromContext returns the W3C traceparent string for ctx, or "" if none.
func TraceParentFromContext(ctx context.Context) string {
	mc := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, mc)
	return mc["traceparent"]
}

// ContextFromTraceParent extracts a W3C traceparent string into ctx.
func ContextFromTraceParent(ctx context.Context, traceParent string) context.Context {
	if traceParent == "" {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier{
		"traceparent": traceParent,
	})
}
