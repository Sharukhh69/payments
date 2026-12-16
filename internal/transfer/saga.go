package transfer

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/sharukhh69/payment/internal/transfer/transferdb"
)

const (
	defaultLeaseDuration = 10 * time.Second
	defaultBatchSize     = 32
	defaultPollInterval  = 250 * time.Millisecond
	stepTimeout          = 5 * time.Second
	maxRetryBackoff      = 30 * time.Second
)

// OrchestratorOption configures an Orchestrator.
type OrchestratorOption func(*Orchestrator)

// WithLeaseDuration overrides the claim lease duration (default 10s).
func WithLeaseDuration(d time.Duration) OrchestratorOption {
	return func(o *Orchestrator) {
		if d > 0 {
			o.lease = d
		}
	}
}

// WithPollInterval overrides the idle poll interval (default 250ms).
func WithPollInterval(d time.Duration) OrchestratorOption {
	return func(o *Orchestrator) {
		if d > 0 {
			o.pollInterval = d
		}
	}
}

// Orchestrator claims due transfer sagas and drives them through Hold,
// Capture, and Release steps concurrently.
type Orchestrator struct {
	store        *Store
	wallet       WalletClient
	logger       *slog.Logger
	metrics      *Metrics
	lease        time.Duration
	pollInterval time.Duration
	wakeCh       chan struct{}
}

// NewOrchestrator creates a saga Orchestrator.
func NewOrchestrator(store *Store, wallet WalletClient, logger *slog.Logger, opts ...OrchestratorOption) *Orchestrator {
	o := &Orchestrator{
		store:        store,
		wallet:       wallet,
		logger:       logger,
		lease:        defaultLeaseDuration,
		pollInterval: defaultPollInterval,
		wakeCh:       make(chan struct{}, 1),
	}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

// Notify wakes the orchestrator immediately when a new transfer is created.
func (o *Orchestrator) Notify() {
	select {
	case o.wakeCh <- struct{}{}:
	default:
	}
}

// Run polls and executes due sagas until ctx is canceled, waiting for all
// in-flight step goroutines to finish before returning.
func (o *Orchestrator) Run(ctx context.Context) {
	for {
		n := o.RunOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if n == defaultBatchSize {
			continue
		}

		timer := time.NewTimer(o.pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-o.wakeCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// RunOnce claims a single batch of due transfers and executes one step for each.
func (o *Orchestrator) RunOnce(ctx context.Context) int {
	claimed, err := o.store.Claim(ctx, o.lease, defaultBatchSize)
	if err != nil {
		if ctx.Err() == nil && o.logger != nil {
			o.logger.WarnContext(ctx, "claim transfers failed", "err", err)
		}
		return 0
	}
	if len(claimed) == 0 {
		return 0
	}

	var wg sync.WaitGroup
	wg.Add(len(claimed))
	for _, t := range claimed {
		go func(tr transferdb.Transfer) {
			defer wg.Done()
			// Use WithoutCancel so an in-flight RPC + DB Advance completes cleanly
			// during graceful shutdown.
			stepCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepTimeout)
			defer cancel()
			o.step(stepCtx, tr)
		}(t)
	}
	wg.Wait()
	return len(claimed)
}

func (o *Orchestrator) step(ctx context.Context, t transferdb.Transfer) {
	switch State(t.State) {
	case StatePending:
		err := o.wallet.Hold(ctx, t.ID, t.UserID, t.FromWalletID, t.Amount, t.Currency)
		if err == nil {
			if _, advErr := o.store.Advance(ctx, t.ID, StatePending, t.Version, StateFundsHeld, nil, time.Now().UTC()); advErr != nil && !errors.Is(advErr, ErrVersionConflict) && o.logger != nil {
				o.logger.WarnContext(ctx, "advance pending->funds_held failed", "transfer_id", t.ID, "err", advErr)
			}
			o.Notify()
			return
		}

		var rej *RejectionError
		if errors.As(err, &rej) {
			reason := rej.Error()
			if _, advErr := o.store.Advance(ctx, t.ID, StatePending, t.Version, StateFailed, &reason, time.Now().UTC()); advErr != nil {
				if !errors.Is(advErr, ErrVersionConflict) && o.logger != nil {
					o.logger.WarnContext(ctx, "advance pending->failed failed", "transfer_id", t.ID, "err", advErr)
				}
			} else if o.metrics != nil {
				o.metrics.completed.WithLabelValues(string(StateFailed)).Inc()
				o.metrics.duration.WithLabelValues(string(StateFailed)).Observe(time.Since(t.CreatedAt).Seconds())
			}
			return
		}

		o.scheduleRetry(ctx, t, err)

	case StateFundsHeld:
		var err error
		if t.TargetCurrency.Valid && t.TargetCurrency.String != "" && t.TargetCurrency.String != t.Currency && t.TargetAmount.Valid {
			if fxClient, ok := o.wallet.(FXWalletClient); ok {
				err = fxClient.CaptureFX(ctx, t.ID, t.ToWalletID, t.TargetAmount.Int64, t.TargetCurrency.String)
			} else {
				err = o.wallet.Capture(ctx, t.ID, t.ToWalletID)
			}
		} else {
			err = o.wallet.Capture(ctx, t.ID, t.ToWalletID)
		}
		if err == nil {
			if _, advErr := o.store.Advance(ctx, t.ID, StateFundsHeld, t.Version, StateCompleted, nil, time.Now().UTC()); advErr != nil {
				if !errors.Is(advErr, ErrVersionConflict) && o.logger != nil {
					o.logger.WarnContext(ctx, "advance funds_held->completed failed", "transfer_id", t.ID, "err", advErr)
				}
			} else if o.metrics != nil {
				o.metrics.completed.WithLabelValues(string(StateCompleted)).Inc()
				o.metrics.duration.WithLabelValues(string(StateCompleted)).Observe(time.Since(t.CreatedAt).Seconds())
			}
			return
		}

		var rej *RejectionError
		if errors.As(err, &rej) {
			reason := rej.Error()
			if _, advErr := o.store.Advance(ctx, t.ID, StateFundsHeld, t.Version, StateCompensating, &reason, time.Now().UTC()); advErr != nil && !errors.Is(advErr, ErrVersionConflict) && o.logger != nil {
				o.logger.WarnContext(ctx, "advance funds_held->compensating failed", "transfer_id", t.ID, "err", advErr)
			}
			o.Notify()
			return
		}

		o.scheduleRetry(ctx, t, err)

	case StateCompensating:
		err := o.wallet.Release(ctx, t.ID)
		if err == nil {
			var reason *string
			if t.FailureReason.Valid {
				s := t.FailureReason.String
				reason = &s
			}
			if _, advErr := o.store.Advance(ctx, t.ID, StateCompensating, t.Version, StateReversed, reason, time.Now().UTC()); advErr != nil {
				if !errors.Is(advErr, ErrVersionConflict) && o.logger != nil {
					o.logger.WarnContext(ctx, "advance compensating->reversed failed", "transfer_id", t.ID, "err", advErr)
				}
			} else if o.metrics != nil {
				o.metrics.completed.WithLabelValues(string(StateReversed)).Inc()
				o.metrics.duration.WithLabelValues(string(StateReversed)).Observe(time.Since(t.CreatedAt).Seconds())
			}
			return
		}

		// Compensation never gives up; retry with backoff.
		o.scheduleRetry(ctx, t, err)
	}
}

func (o *Orchestrator) scheduleRetry(ctx context.Context, t transferdb.Transfer, cause error) {
	if o.metrics != nil {
		o.metrics.retries.WithLabelValues(t.State).Inc()
	}
	if o.logger != nil {
		o.logger.WarnContext(ctx, "transfer step transient error; scheduling retry",
			"transfer_id", t.ID,
			"state", t.State,
			"attempt", t.Attempts,
			"err", cause,
		)
	}
	nextAt := time.Now().UTC().Add(retryBackoff(t.Attempts))
	if _, err := o.store.Retry(ctx, t.ID, t.Version, nextAt); err != nil && !errors.Is(err, ErrVersionConflict) && o.logger != nil {
		o.logger.WarnContext(ctx, "schedule retry failed", "transfer_id", t.ID, "err", err)
	}
}

func retryBackoff(attempts int32) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	shift := min(attempts-1, 5)
	ceiling := (100 * time.Millisecond) << shift
	if ceiling > maxRetryBackoff {
		ceiling = maxRetryBackoff
	}
	return rand.N(ceiling)
}
