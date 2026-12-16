package notification

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sharukhh69/payment/internal/platform/metrics"
)

// Metrics holds Prometheus collectors for notification delivery, consumer outcomes,
// and Dead-Letter Queue depth/replays.
type Metrics struct {
	emailsTotal   *prometheus.CounterVec
	consumerTotal *prometheus.CounterVec
	dlqItems      prometheus.Gauge
	dlqReplays    *prometheus.CounterVec
}

// NewMetrics registers notification Prometheus metrics on reg.
func NewMetrics(reg *metrics.Registry) *Metrics {
	if reg == nil {
		return nil
	}
	m := &Metrics{
		emailsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notification_emails_total",
			Help: "Total notification emails attempted.",
		}, []string{"event_type", "status"}),
		consumerTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notification_consumer_messages_total",
			Help: "Total JetStream messages processed by outcome.",
		}, []string{"subject", "outcome"}),
		dlqItems: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "notification_dlq_items",
			Help: "Current number of pending dead-lettered notifications.",
		}),
		dlqReplays: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notification_dlq_replays_total",
			Help: "Total DLQ replay attempts by outcome.",
		}, []string{"outcome"}),
	}
	reg.MustRegister(m.emailsTotal, m.consumerTotal, m.dlqItems, m.dlqReplays)
	return m
}
