package metrics

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// Registry holds a scoped Prometheus registry and standard HTTP/gRPC collectors
// for a single service, avoiding global-registry collisions in tests.
type Registry struct {
	service string
	reg     *prometheus.Registry

	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec
	grpcSrvReqs  *prometheus.CounterVec
	grpcSrvDur   *prometheus.HistogramVec
	grpcCliReqs  *prometheus.CounterVec
	grpcCliDur   *prometheus.HistogramVec
}

// NewRegistry creates a scoped Prometheus registry for service with Go, process,
// HTTP, and gRPC collectors registered.
func NewRegistry(service string) *Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	r := &Registry{
		service: service,
		reg:     reg,
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total number of HTTP requests handled.",
		}, []string{"service", "method", "route", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "HTTP request latency in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"service", "method", "route", "status"}),
		grpcSrvReqs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "grpc_server_requests_total",
			Help: "Total number of gRPC server requests handled.",
		}, []string{"service", "method", "code"}),
		grpcSrvDur: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "grpc_server_duration_seconds",
			Help:    "gRPC server request latency in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"service", "method", "code"}),
		grpcCliReqs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "grpc_client_requests_total",
			Help: "Total number of gRPC client requests sent.",
		}, []string{"service", "method", "code"}),
		grpcCliDur: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "grpc_client_duration_seconds",
			Help:    "gRPC client request latency in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"service", "method", "code"}),
	}

	reg.MustRegister(
		r.httpRequests,
		r.httpDuration,
		r.grpcSrvReqs,
		r.grpcSrvDur,
		r.grpcCliReqs,
		r.grpcCliDur,
	)
	return r
}

// PrometheusRegistry returns the underlying *prometheus.Registry.
func (r *Registry) PrometheusRegistry() *prometheus.Registry {
	return r.reg
}

// MustRegister registers additional domain collectors on the scoped registry.
func (r *Registry) MustRegister(cs ...prometheus.Collector) {
	r.reg.MustRegister(cs...)
}

// Handler returns an http.Handler serving Prometheus exposition format for /metrics.
func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.wroteHeader {
		return
	}
	sr.status = code
	sr.wroteHeader = true
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if !sr.wroteHeader {
		sr.WriteHeader(http.StatusOK)
	}
	return sr.ResponseWriter.Write(p)
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

// HTTPMiddleware records http_requests_total and http_request_duration_seconds
// with bounded route labels (using r.Pattern or "unmatched").
func (r *Registry) HTTPMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/metrics" {
				next.ServeHTTP(w, req)
				return
			}

			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, req)

			route := req.Pattern
			if route == "" {
				route = "unmatched"
			}
			code := strconv.Itoa(rec.status)
			r.httpRequests.WithLabelValues(r.service, req.Method, route, code).Inc()
			r.httpDuration.WithLabelValues(r.service, req.Method, route, code).Observe(time.Since(start).Seconds())
		})
	}
}

// UnaryServerInterceptor records grpc_server_requests_total and grpc_server_duration_seconds.
func (r *Registry) UnaryServerInterceptor() grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		code := status.Code(err).String()
		r.grpcSrvReqs.WithLabelValues(r.service, info.FullMethod, code).Inc()
		r.grpcSrvDur.WithLabelValues(r.service, info.FullMethod, code).Observe(time.Since(start).Seconds())
		return resp, err
	}
}

// UnaryClientInterceptor records grpc_client_requests_total and grpc_client_duration_seconds.
func (r *Registry) UnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		start := time.Now()
		err := invoker(ctx, method, req, reply, cc, opts...)
		code := status.Code(err).String()
		r.grpcCliReqs.WithLabelValues(r.service, method, code).Inc()
		r.grpcCliDur.WithLabelValues(r.service, method, code).Observe(time.Since(start).Seconds())
		return err
	}
}
