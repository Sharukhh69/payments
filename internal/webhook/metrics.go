package webhook

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sharukhh69/payment/internal/platform/metrics"
)

// Metrics holds Prometheus collectors for outbound webhook deliveries and DLQ routing.
type Metrics struct {
	deliveries *prometheus.CounterVec
	duration   *prometheus.HistogramVec
	dlq        *prometheus.CounterVec
}

// NewMetrics registers webhook Prometheus metrics on reg.
func NewMetrics(reg *metrics.Registry) *Metrics {
	if reg == nil {
		return nil
	}
	m := &Metrics{
		deliveries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_deliveries_total",
			Help: "Total outbound webhook delivery attempts by event_type and status.",
		}, []string{"event_type", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "webhook_delivery_duration_seconds",
			Help:    "Outbound webhook HTTP delivery latency in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"event_type", "status"}),
		dlq: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_dlq_total",
			Help: "Total outbound webhook deliveries exhausted and routed to failed/DLQ.",
		}, []string{"event_type"}),
	}
	reg.MustRegister(m.deliveries, m.duration, m.dlq)
	return m
}
