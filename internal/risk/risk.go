package risk

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Decision represents the outcome of a pre-transfer risk evaluation.
type Decision string

const (
	DecisionAllow   Decision = "allow"
	DecisionReview  Decision = "review"
	DecisionDecline Decision = "decline"
)

// Input holds all attributes evaluated by the risk engine for an outbound transfer.
type Input struct {
	TransferID       uuid.UUID
	UserID           uuid.UUID
	FromWalletID     uuid.UUID
	ToWalletID       uuid.UUID
	Amount           int64
	Currency         string
	TargetAmount     int64
	TargetCurrency   string
	IdempotencyKey   string
	AccountCreatedAt *time.Time
	Now              time.Time
}

// Reason describes a single triggered risk rule.
type Reason struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Score   int    `json:"score"`
}

// Result is the structured output of a risk evaluation.
type Result struct {
	Decision    Decision  `json:"decision"`
	Score       int       `json:"score"`
	Reasons     []Reason  `json:"reasons"`
	EvaluatedAt time.Time `json:"evaluated_at"`
}

// FormatReasons returns a human-readable summary of triggered rule codes/messages.
func (r Result) FormatReasons() string {
	if len(r.Reasons) == 0 {
		return string(r.Decision)
	}
	parts := make([]string, 0, len(r.Reasons))
	for _, reason := range r.Reasons {
		parts = append(parts, fmt.Sprintf("%s: %s", reason.Code, reason.Message))
	}
	return strings.Join(parts, "; ")
}

// Evaluator evaluates outbound transfers for fraud and risk before funds are held.
type Evaluator interface {
	Evaluate(ctx context.Context, in Input) (Result, error)
}

// VelocityStore tracks sliding-window transfer counts and cumulative minor-unit volumes.
type VelocityStore interface {
	RecordAndCheck(ctx context.Context, key string, window time.Duration, amount int64, now time.Time) (count int64, volume int64, err error)
}

// Config configures the deterministic risk rules and score thresholds.
type Config struct {
	SingleTransferReview    int64
	SingleTransferMax       int64
	VelocityWindow          time.Duration
	VelocityMaxCount        int64
	VelocityMaxVolume       int64
	RepeatRecipientWindow   time.Duration
	RepeatRecipientMaxCount int64
	MinAccountAge           time.Duration
	BlockedIDs              map[uuid.UUID]bool
	ReviewThreshold         int
	DeclineThreshold        int
}

// DefaultConfig returns sensible production defaults for risk evaluation.
func DefaultConfig() Config {
	return Config{
		SingleTransferReview:    5_000_00,  // $5,000.00
		SingleTransferMax:       10_000_00, // $10,000.00
		VelocityWindow:          time.Minute,
		VelocityMaxCount:        10,
		VelocityMaxVolume:       20_000_00, // $20,000.00 / min
		RepeatRecipientWindow:   30 * time.Second,
		RepeatRecipientMaxCount: 3,
		ReviewThreshold:         50,
		DeclineThreshold:        80,
	}
}

// Engine evaluates composable pre-transfer fraud & risk rules.
type Engine struct {
	cfg      Config
	velocity VelocityStore
	metrics  *Metrics
}

// EngineOption configures an Engine.
type EngineOption func(*Engine)

// WithMetrics attaches Prometheus risk metrics to Engine.
func WithMetrics(m *Metrics) EngineOption {
	return func(e *Engine) {
		e.metrics = m
	}
}

// NewEngine creates a risk Engine with cfg and velocity store (defaults to MemoryVelocityStore if nil).
func NewEngine(cfg Config, velocity VelocityStore, opts ...EngineOption) *Engine {
	if cfg.ReviewThreshold <= 0 {
		cfg.ReviewThreshold = 50
	}
	if cfg.DeclineThreshold <= 0 {
		cfg.DeclineThreshold = 80
	}
	if velocity == nil {
		velocity = NewMemoryVelocityStore()
	}
	e := &Engine{
		cfg:      cfg,
		velocity: velocity,
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// Evaluate runs all configured rules inside an OpenTelemetry span and returns the aggregated decision.
func (e *Engine) Evaluate(ctx context.Context, in Input) (Result, error) {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	start := time.Now()

	ctx, span := otel.Tracer("risk").Start(ctx, "risk.evaluate",
		trace.WithAttributes(
			attribute.String("transfer.id", in.TransferID.String()),
			attribute.String("user.id", in.UserID.String()),
			attribute.Int64("transfer.amount", in.Amount),
			attribute.String("transfer.currency", in.Currency),
		),
	)
	defer span.End()

	var reasons []Reason
	score := 0
	addReason := func(code, msg string, pts int) {
		reasons = append(reasons, Reason{Code: code, Message: msg, Score: pts})
		score += pts
	}

	// 1. Self-transfer check (same wallet).
	if in.FromWalletID != uuid.Nil && in.FromWalletID == in.ToWalletID {
		addReason("self_transfer", "sender and recipient wallet cannot be identical", 100)
	}

	// 2. Blocklist check (user or wallet).
	if len(e.cfg.BlockedIDs) > 0 {
		if e.cfg.BlockedIDs[in.UserID] || e.cfg.BlockedIDs[in.FromWalletID] || e.cfg.BlockedIDs[in.ToWalletID] {
			addReason("blocked_account", "account or wallet is on the risk blocklist", 100)
		}
	}

	// 3. Single-transaction amount thresholds.
	if e.cfg.SingleTransferMax > 0 && in.Amount > e.cfg.SingleTransferMax {
		addReason(
			"single_transfer_limit_exceeded",
			fmt.Sprintf("amount %d exceeds maximum single transfer limit %d", in.Amount, e.cfg.SingleTransferMax),
			100,
		)
	} else if e.cfg.SingleTransferReview > 0 && in.Amount >= e.cfg.SingleTransferReview {
		addReason(
			"single_transfer_review_threshold",
			fmt.Sprintf("amount %d meets or exceeds manual review threshold %d", in.Amount, e.cfg.SingleTransferReview),
			e.cfg.ReviewThreshold,
		)
	}

	// 4. New account high-value check.
	if e.cfg.MinAccountAge > 0 && in.AccountCreatedAt != nil && now.Sub(*in.AccountCreatedAt) < e.cfg.MinAccountAge {
		addReason(
			"account_too_new",
			fmt.Sprintf("account age %s is below minimum %s", now.Sub(*in.AccountCreatedAt).Round(time.Second), e.cfg.MinAccountAge),
			e.cfg.ReviewThreshold,
		)
	}

	// 5. Sliding-window sender velocity (count + cumulative volume).
	if e.velocity != nil && e.cfg.VelocityWindow > 0 && (e.cfg.VelocityMaxCount > 0 || e.cfg.VelocityMaxVolume > 0) {
		key := fmt.Sprintf("risk:vel:sender:%s:%s", in.UserID, in.Currency)
		count, volume, err := e.velocity.RecordAndCheck(ctx, key, e.cfg.VelocityWindow, in.Amount, now)
		if err != nil {
			return Result{}, fmt.Errorf("velocity check: %w", err)
		}
		if e.cfg.VelocityMaxCount > 0 && count > e.cfg.VelocityMaxCount {
			addReason(
				"velocity_tx_count_exceeded",
				fmt.Sprintf("sender transfer count %d exceeds %d per %s", count, e.cfg.VelocityMaxCount, e.cfg.VelocityWindow),
				100,
			)
		}
		if e.cfg.VelocityMaxVolume > 0 && volume > e.cfg.VelocityMaxVolume {
			addReason(
				"velocity_volume_exceeded",
				fmt.Sprintf("sender volume %d exceeds %d per %s", volume, e.cfg.VelocityMaxVolume, e.cfg.VelocityWindow),
				100,
			)
		}
	}

	// 6. Rapid repeated transfers to the same recipient.
	if e.velocity != nil && e.cfg.RepeatRecipientWindow > 0 && e.cfg.RepeatRecipientMaxCount > 0 {
		key := fmt.Sprintf("risk:vel:pair:%s:%s", in.FromWalletID, in.ToWalletID)
		count, _, err := e.velocity.RecordAndCheck(ctx, key, e.cfg.RepeatRecipientWindow, in.Amount, now)
		if err != nil {
			return Result{}, fmt.Errorf("repeat recipient check: %w", err)
		}
		if count > e.cfg.RepeatRecipientMaxCount {
			addReason(
				"rapid_repeat_recipient",
				fmt.Sprintf("repeated transfers (%d) to recipient %s within %s", count, in.ToWalletID, e.cfg.RepeatRecipientWindow),
				e.cfg.ReviewThreshold,
			)
		}
	}

	if score > 100 {
		score = 100
	}

	decision := DecisionAllow
	switch {
	case score >= e.cfg.DeclineThreshold:
		decision = DecisionDecline
	case score >= e.cfg.ReviewThreshold:
		decision = DecisionReview
	}

	ruleCodes := make([]string, 0, len(reasons))
	for _, r := range reasons {
		ruleCodes = append(ruleCodes, r.Code)
	}
	span.SetAttributes(
		attribute.String("risk.decision", string(decision)),
		attribute.Int("risk.score", score),
		attribute.StringSlice("risk.rules", ruleCodes),
	)

	res := Result{
		Decision:    decision,
		Score:       score,
		Reasons:     reasons,
		EvaluatedAt: now,
	}
	e.metrics.record(res, time.Since(start))
	return res, nil
}

type memoryEvent struct {
	ts     time.Time
	amount int64
}

// MemoryVelocityStore is a thread-safe sliding-window VelocityStore for unit tests and local runs.
type MemoryVelocityStore struct {
	mu     sync.Mutex
	events map[string][]memoryEvent
}

// NewMemoryVelocityStore creates a MemoryVelocityStore.
func NewMemoryVelocityStore() *MemoryVelocityStore {
	return &MemoryVelocityStore{
		events: make(map[string][]memoryEvent),
	}
}

func (m *MemoryVelocityStore) RecordAndCheck(_ context.Context, key string, window time.Duration, amount int64, now time.Time) (int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cutoff := now.Add(-window)
	existing := m.events[key]
	kept := existing[:0]
	var vol int64
	for _, ev := range existing {
		if !ev.ts.Before(cutoff) {
			kept = append(kept, ev)
			vol += ev.amount
		}
	}
	kept = append(kept, memoryEvent{ts: now, amount: amount})
	vol += amount
	m.events[key] = kept

	return int64(len(kept)), vol, nil
}
