package wallet

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sharukhh69/payment/internal/platform/metrics"
)

// Metrics holds Prometheus collectors for wallet and double-entry ledger operations.
type Metrics struct {
	operations    *prometheus.CounterVec
	discrepancies prometheus.Counter
	fxConversions *prometheus.CounterVec
}

// NewMetrics registers wallet/ledger Prometheus metrics on reg.
func NewMetrics(reg *metrics.Registry) *Metrics {
	if reg == nil {
		return nil
	}
	m := &Metrics{
		operations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "wallet_ledger_operations_total",
			Help: "Total wallet and ledger operations by operation and status.",
		}, []string{"operation", "status"}),
		discrepancies: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "wallet_ledger_discrepancies_total",
			Help: "Total ledger double-entry or balance discrepancies detected.",
		}),
		fxConversions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "wallet_fx_conversions_total",
			Help: "Total multi-currency FX conversions by source, target currency, and status.",
		}, []string{"from_currency", "to_currency", "status"}),
	}
	reg.MustRegister(m.operations, m.discrepancies, m.fxConversions)
	return m
}

func (m *Metrics) recordOp(op string, err error) {
	if m == nil {
		return
	}
	status := "ok"
	if err != nil {
		status = "error"
	}
	m.operations.WithLabelValues(op, status).Inc()
}

func (m *Metrics) recordFX(fromCurrency, toCurrency string, err error) {
	if m == nil {
		return
	}
	status := "ok"
	if err != nil {
		status = "error"
	}
	m.fxConversions.WithLabelValues(fromCurrency, toCurrency, status).Inc()
}
