package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/sharukhh69/payment/internal/platform/config"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
)

func setupTestTracer(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	p, err := telemetry.Init(context.Background(), telemetry.Options{
		ServiceName:    "test-service",
		ServiceVersion: "v0.0.1",
		Environment:    "test",
		Enabled:        true,
		SampleRate:     1.0,
		SpanProcessor:  sdktrace.NewSimpleSpanProcessor(exp),
	})
	if err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() {
		_ = p.Shutdown(context.Background())
	})
	return exp
}

func TestInit_DisabledNoopAndShutdown(t *testing.T) {
	p, err := telemetry.Init(context.Background(), telemetry.Options{
		ServiceName: "noop-svc",
		Enabled:     false,
	})
	if err != nil {
		t.Fatalf("Init disabled failed: %v", err)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown disabled failed: %v", err)
	}

	_, span := otel.Tracer("test").Start(context.Background(), "noop-op")
	if span.SpanContext().IsValid() {
		t.Fatal("expected invalid SpanContext when telemetry is disabled")
	}
	span.End()
}

func TestTelemetryConfig(t *testing.T) {
	env := config.New(func(string) (string, bool) { return "", false })
	cfg := env.Telemetry()
	if err := env.Err(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("expected Enabled=false by default when endpoint unset")
	}

	env2 := config.New(func(k string) (string, bool) {
		m := map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "jaeger:4317",
			"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
			"OTEL_TRACES_SAMPLER_ARG":     "0.5",
		}
		v, ok := m[k]
		return v, ok
	})
	cfg2 := env2.Telemetry()
	if err := env2.Err(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg2.Enabled || cfg2.Endpoint != "jaeger:4317" || cfg2.SampleRate != 0.5 {
		t.Fatalf("unexpected telemetry config: %+v", cfg2)
	}

	envBad := config.New(func(k string) (string, bool) {
		if k == "OTEL_TRACES_SAMPLER_ARG" {
			return "2.0", true
		}
		return "", false
	})
	_ = envBad.Telemetry()
	if envBad.Err() == nil {
		t.Fatal("expected error for OTEL_TRACES_SAMPLER_ARG=2.0")
	}
}

func TestHTTPPropagation(t *testing.T) {
	_ = setupTestTracer(t)

	var serverTraceID string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		serverTraceID = trace.SpanContextFromContext(r.Context()).TraceID().String()
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(httpx.Chain(mux, httpx.RequestID, httpx.Tracing("http-test")))
	defer srv.Close()

	ctx, rootSpan := otel.Tracer("client").Start(context.Background(), "root-http-call")
	rootTraceID := rootSpan.SpanContext().TraceID().String()

	client := &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/ping", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("http Do: %v", err)
	}
	_ = resp.Body.Close()
	rootSpan.End()

	if serverTraceID != rootTraceID {
		t.Fatalf("HTTP trace_id mismatch: server=%s, client=%s", serverTraceID, rootTraceID)
	}
}

type traceInspectServer struct {
	healthpb.UnimplementedHealthServer
	onCheck func(ctx context.Context)
}

func (s *traceInspectServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if s.onCheck != nil {
		s.onCheck(ctx)
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func TestGRPCPropagation(t *testing.T) {
	_ = setupTestTracer(t)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	var serverTraceID string
	grpcSrv := grpcx.NewServer(nil)
	healthpb.RegisterHealthServer(grpcSrv, &traceInspectServer{
		onCheck: func(ctx context.Context) {
			serverTraceID = trace.SpanContextFromContext(ctx).TraceID().String()
		},
	})
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	conn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	ctx, rootSpan := otel.Tracer("grpc-client").Start(context.Background(), "root-grpc-call")
	rootTraceID := rootSpan.SpanContext().TraceID().String()

	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("grpc Check: %v", err)
	}
	rootSpan.End()

	if serverTraceID != rootTraceID {
		t.Fatalf("gRPC trace_id mismatch: server=%s, client=%s", serverTraceID, rootTraceID)
	}
}

func TestNATSPropagation(t *testing.T) {
	_ = setupTestTracer(t)

	ctx, span := otel.Tracer("outbox").Start(context.Background(), "publish-event")
	wantTraceID := span.SpanContext().TraceID().String()

	hdr := nats.Header{}
	telemetry.InjectNATS(ctx, hdr)
	if hdr.Get("traceparent") == "" {
		t.Fatal("expected traceparent header to be injected")
	}

	extracted := telemetry.ExtractNATS(context.Background(), hdr)
	gotTraceID := trace.SpanContextFromContext(extracted).TraceID().String()
	if gotTraceID != wantTraceID {
		t.Fatalf("NATS header trace_id mismatch: got=%s, want=%s", gotTraceID, wantTraceID)
	}

	tp := telemetry.TraceParentFromContext(ctx)
	fromTP := telemetry.ContextFromTraceParent(context.Background(), tp)
	if got := trace.SpanContextFromContext(fromTP).TraceID().String(); got != wantTraceID {
		t.Fatalf("TraceParent fallback mismatch: got=%s, want=%s", got, wantTraceID)
	}
	span.End()
}

func TestSlogTraceCorrelation(t *testing.T) {
	_ = setupTestTracer(t)

	var buf bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "corr-svc",
		Version: "v1",
		Level:   slog.LevelInfo,
		Format:  "json",
		Out:     &buf,
	})

	ctx, span := otel.Tracer("test").Start(context.Background(), "work")
	wantTraceID := span.SpanContext().TraceID().String()
	wantSpanID := span.SpanContext().SpanID().String()

	logger.InfoContext(ctx, "processing payment")
	span.End()

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("unmarshal log json: %v (%s)", err, buf.String())
	}
	if record["trace_id"] != wantTraceID {
		t.Fatalf("log trace_id = %v, want %s", record["trace_id"], wantTraceID)
	}
	if record["span_id"] != wantSpanID {
		t.Fatalf("log span_id = %v, want %s", record["span_id"], wantSpanID)
	}
}
