package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
)

const (
	defaultBatchSize = 100
	minPollInterval  = 50 * time.Millisecond
	maxPollInterval  = 5 * time.Second
)

// Option configures a Relay.
type Option func(*Relay)

// WithBatchSize overrides the maximum outbox rows claimed per batch (default 100).
func WithBatchSize(n int) Option {
	return func(r *Relay) {
		if n > 0 {
			r.batchSize = n
		}
	}
}

// WithTable overrides the outbox table name (primarily for isolated tests).
func WithTable(table string) Option {
	return func(r *Relay) {
		if table != "" {
			r.table = table
		}
	}
}

type relayMetrics struct {
	service   string
	published *prometheus.CounterVec
	errors    *prometheus.CounterVec
	pending   *prometheus.GaugeVec
}

// WithMetrics attaches Prometheus outbox metrics to the Relay.
func WithMetrics(reg *metrics.Registry, service string) Option {
	return func(r *Relay) {
		if reg == nil {
			return
		}
		m := &relayMetrics{
			service: service,
			published: prometheus.NewCounterVec(prometheus.CounterOpts{
				Name: "outbox_published_total",
				Help: "Total outbox events published to NATS JetStream.",
			}, []string{"service", "subject"}),
			errors: prometheus.NewCounterVec(prometheus.CounterOpts{
				Name: "outbox_publish_errors_total",
				Help: "Total outbox publish errors.",
			}, []string{"service", "subject"}),
			pending: prometheus.NewGaugeVec(prometheus.GaugeOpts{
				Name: "outbox_pending_count",
				Help: "Current number of unpublished rows in the outbox.",
			}, []string{"service"}),
		}
		reg.MustRegister(m.published, m.errors, m.pending)
		m.pending.WithLabelValues(service).Set(0)
		r.metrics = m
	}
}

// Relay publishes unpublished outbox rows to NATS JetStream in order, woken by
// Postgres LISTEN/NOTIFY with exponential-backoff fallback polling.
type Relay struct {
	pool      *pgxpool.Pool
	js        jetstream.JetStream
	logger    *slog.Logger
	table     string
	batchSize int
	metrics   *relayMetrics
}

// NewRelay creates a Relay backed by pool and js.
func NewRelay(pool *pgxpool.Pool, js jetstream.JetStream, logger *slog.Logger, opts ...Option) *Relay {
	r := &Relay{
		pool:      pool,
		js:        js,
		logger:    logger,
		table:     "outbox",
		batchSize: defaultBatchSize,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

type outboxRow struct {
	seq     int64
	id      uuid.UUID
	subject string
	payload []byte
}

// PublishBatch claims up to 100 unpublished rows with FOR UPDATE SKIP LOCKED,
// publishes each to JetStream with MsgID deduplication, marks published rows,
// and commits. Returns the number of rows published in this batch.
func (r *Relay) PublishBatch(ctx context.Context) (int, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("begin outbox batch tx: %w", err)
	}
	defer tx.Rollback(ctx)

	query := fmt.Sprintf(`
		SELECT seq, id, subject, payload
		FROM %s
		WHERE published_at IS NULL
		ORDER BY seq
		LIMIT %d
		FOR UPDATE SKIP LOCKED
	`, r.table, r.batchSize)

	rows, err := tx.Query(ctx, query)
	if err != nil {
		return 0, fmt.Errorf("select outbox rows: %w", err)
	}

	claimed := make([]outboxRow, 0, r.batchSize)
	for rows.Next() {
		var row outboxRow
		if err := rows.Scan(&row.seq, &row.id, &row.subject, &row.payload); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan outbox row: %w", err)
		}
		claimed = append(claimed, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate outbox rows: %w", err)
	}
	rows.Close()

	if len(claimed) == 0 {
		if r.metrics != nil {
			r.metrics.pending.WithLabelValues(r.metrics.service).Set(0)
		}
		return 0, nil
	}

	if r.metrics != nil {
		var pendingCount int64
		countQuery := fmt.Sprintf(`SELECT count(*) FROM %s WHERE published_at IS NULL`, r.table)
		if err := tx.QueryRow(ctx, countQuery).Scan(&pendingCount); err == nil {
			r.metrics.pending.WithLabelValues(r.metrics.service).Set(float64(pendingCount))
		}
	}

	publishedSeqs := make([]int64, 0, len(claimed))
	for _, row := range claimed {
		if err := r.publishRow(ctx, row); err != nil {
			if r.metrics != nil {
				r.metrics.errors.WithLabelValues(r.metrics.service, row.subject).Inc()
			}
			if r.logger != nil {
				r.logger.WarnContext(ctx, "outbox publish failed", "seq", row.seq, "id", row.id, "subject", row.subject, "err", err)
			}
			break // Preserve order; mark anything already published below.
		}
		if r.metrics != nil {
			r.metrics.published.WithLabelValues(r.metrics.service, row.subject).Inc()
		}
		publishedSeqs = append(publishedSeqs, row.seq)
	}

	if len(publishedSeqs) == 0 {
		return 0, errors.New("outbox batch publish failed on first message")
	}

	markQuery := fmt.Sprintf(`UPDATE %s SET published_at = now() WHERE seq = ANY($1)`, r.table)
	if _, err := tx.Exec(ctx, markQuery, publishedSeqs); err != nil {
		return 0, fmt.Errorf("mark outbox published: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit outbox batch: %w", err)
	}
	return len(publishedSeqs), nil
}

func (r *Relay) publishRow(ctx context.Context, row outboxRow) error {
	var envelope struct {
		TraceParent string `json:"traceparent"`
	}
	_ = json.Unmarshal(row.payload, &envelope)

	pubCtx := telemetry.ContextFromTraceParent(ctx, envelope.TraceParent)
	pubCtx, span := otel.Tracer("outbox").Start(pubCtx, "outbox.publish "+row.subject,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("messaging.system", "nats"),
			attribute.String("messaging.destination.name", row.subject),
			attribute.String("messaging.message.id", row.id.String()),
		),
	)
	defer span.End()

	msg := &nats.Msg{
		Subject: row.subject,
		Data:    row.payload,
		Header:  nats.Header{},
	}
	msg.Header.Set(jetstream.MsgIDHeader, row.id.String())
	telemetry.InjectNATS(pubCtx, msg.Header)

	if _, err := r.js.PublishMsg(pubCtx, msg); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	return nil
}

// Run drains the outbox until ctx is canceled, waking on LISTEN outbox
// notifications and falling back to exponential-backoff polling (50ms..5s).
func (r *Relay) Run(ctx context.Context) {
	notifyCh := make(chan struct{}, 1)
	go r.listenLoop(ctx, notifyCh)

	backoff := minPollInterval
	for {
		for {
			n, err := r.PublishBatch(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if r.logger != nil {
					r.logger.WarnContext(ctx, "outbox relay batch error", "err", err)
				}
				break
			}
			if n == 0 {
				backoff = minPollInterval
				break
			}
			backoff = minPollInterval
			if n < defaultBatchSize {
				break
			}
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-notifyCh:
			timer.Stop()
			backoff = minPollInterval
		case <-timer.C:
			backoff *= 2
			if backoff > maxPollInterval {
				backoff = maxPollInterval
			}
		}
	}
}

func (r *Relay) listenLoop(ctx context.Context, notifyCh chan<- struct{}) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := r.listenOnce(ctx, notifyCh); err != nil && ctx.Err() == nil {
			if r.logger != nil {
				r.logger.WarnContext(ctx, "outbox LISTEN connection error; reconnecting", "err", err)
			}
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (r *Relay) listenOnce(ctx context.Context, notifyCh chan<- struct{}) error {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "LISTEN outbox"); err != nil {
		return err
	}

	for {
		if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
			return err
		}
		select {
		case notifyCh <- struct{}{}:
		default:
		}
	}
}
