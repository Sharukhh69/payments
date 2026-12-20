package reconciliation

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sharukhh69/payment/internal/platform/metrics"
)

// Metrics holds Prometheus collectors for daily ledger and cross-service reconciliation.
type Metrics struct {
	runsTotal          *prometheus.CounterVec
	discrepanciesTotal *prometheus.CounterVec
	discrepanciesCurr  prometheus.Gauge
	durationSeconds    prometheus.Histogram
}

// NewMetrics registers reconciliation Prometheus collectors on reg.
func NewMetrics(reg *metrics.Registry) *Metrics {
	if reg == nil {
		return nil
	}
	m := &Metrics{
		runsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "reconciliation_runs_total",
			Help: "Total reconciliation runs by status (clean, discrepancy, failed).",
		}, []string{"status"}),
		discrepanciesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "reconciliation_discrepancies_total",
			Help: "Total reconciliation discrepancies detected by check_type.",
		}, []string{"check_type"}),
		discrepanciesCurr: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ledger_discrepancies_current",
			Help: "Current number of ledger discrepancies detected in the latest reconciliation run.",
		}),
		durationSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "reconciliation_duration_seconds",
			Help:    "Duration of reconciliation runs in seconds.",
			Buckets: prometheus.DefBuckets,
		}),
	}
	reg.MustRegister(m.runsTotal, m.discrepanciesTotal, m.discrepanciesCurr, m.durationSeconds)
	return m
}

func (m *Metrics) recordRun(status string, durationSec float64, discrepancies []Discrepancy) {
	if m == nil {
		return
	}
	m.runsTotal.WithLabelValues(status).Inc()
	m.durationSeconds.Observe(durationSec)
	if status != RunStatusFailed {
		m.discrepanciesCurr.Set(float64(len(discrepancies)))
	}
	for _, d := range discrepancies {
		m.discrepanciesTotal.WithLabelValues(d.CheckType).Inc()
	}
}
