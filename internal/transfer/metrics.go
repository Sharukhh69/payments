package transfer

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sharukhh69/payment/internal/platform/metrics"
)

// Metrics holds Prometheus collectors for the transfer saga orchestrator.
type Metrics struct {
	completed *prometheus.CounterVec
	retries   *prometheus.CounterVec
	duration  *prometheus.HistogramVec
}

// NewMetrics registers transfer saga Prometheus metrics on reg.
func NewMetrics(reg *metrics.Registry) *Metrics {
	if reg == nil {
		return nil
	}
	m := &Metrics{
		completed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "transfer_saga_completed_total",
			Help: "Total transfer sagas reaching a terminal state.",
		}, []string{"final_state"}),
		retries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "transfer_saga_step_retries_total",
			Help: "Total transient saga step retries scheduled.",
		}, []string{"state"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "transfer_saga_duration_seconds",
			Help:    "End-to-end transfer saga duration in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"final_state"}),
	}
	reg.MustRegister(m.completed, m.retries, m.duration)
	return m
}

// WithMetrics attaches Prometheus saga metrics to Orchestrator.
func WithMetrics(m *Metrics) OrchestratorOption {
	return func(o *Orchestrator) {
		o.metrics = m
	}
}
