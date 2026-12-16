package risk

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sharukhh69/payment/internal/platform/metrics"
)

// Metrics holds Prometheus collectors for pre-transfer fraud & risk evaluations.
type Metrics struct {
	evaluations *prometheus.CounterVec
	rules       *prometheus.CounterVec
	duration    *prometheus.HistogramVec
}

// NewMetrics registers risk Prometheus metrics on reg.
func NewMetrics(reg *metrics.Registry) *Metrics {
	if reg == nil {
		return nil
	}
	m := &Metrics{
		evaluations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "risk_evaluations_total",
			Help: "Total pre-transfer risk evaluations by decision.",
		}, []string{"decision"}),
		rules: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "risk_triggered_rules_total",
			Help: "Total risk rules triggered by rule code.",
		}, []string{"rule"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "risk_evaluation_duration_seconds",
			Help:    "Pre-transfer risk evaluation latency in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"decision"}),
	}
	reg.MustRegister(m.evaluations, m.rules, m.duration)
	return m
}

func (m *Metrics) record(res Result, elapsed time.Duration) {
	if m == nil {
		return
	}
	dec := string(res.Decision)
	m.evaluations.WithLabelValues(dec).Inc()
	m.duration.WithLabelValues(dec).Observe(elapsed.Seconds())
	for _, r := range res.Reasons {
		m.rules.WithLabelValues(r.Code).Inc()
	}
}
