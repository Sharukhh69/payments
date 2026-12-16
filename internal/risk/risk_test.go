package risk_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/risk"
)

func TestEngine_AmountThresholdsAndBlocklist(t *testing.T) {
	t.Parallel()

	blockedUser := uuid.New()
	cfg := risk.DefaultConfig()
	cfg.SingleTransferReview = 5_000_00
	cfg.SingleTransferMax = 10_000_00
	cfg.BlockedIDs = map[uuid.UUID]bool{blockedUser: true}

	engine := risk.NewEngine(cfg, risk.NewMemoryVelocityStore(), risk.WithMetrics(risk.NewMetrics(metrics.NewRegistry("risk-test"))))
	ctx := context.Background()

	// 1. Clean transfer below review threshold -> allow.
	resAllow, err := engine.Evaluate(ctx, risk.Input{
		TransferID:   uuid.New(),
		UserID:       uuid.New(),
		FromWalletID: uuid.New(),
		ToWalletID:   uuid.New(),
		Amount:       1_000_00,
		Currency:     "USD",
	})
	if err != nil || resAllow.Decision != risk.DecisionAllow || resAllow.Score != 0 {
		t.Fatalf("clean transfer = (%+v, %v), want allow/0", resAllow, err)
	}

	// 2. Transfer >= review threshold and <= max -> review.
	resReview, err := engine.Evaluate(ctx, risk.Input{
		TransferID:   uuid.New(),
		UserID:       uuid.New(),
		FromWalletID: uuid.New(),
		ToWalletID:   uuid.New(),
		Amount:       6_000_00,
		Currency:     "USD",
	})
	if err != nil || resReview.Decision != risk.DecisionReview {
		t.Fatalf("review transfer = (%+v, %v), want review", resReview, err)
	}

	// 3. Transfer > max -> decline.
	resDecline, err := engine.Evaluate(ctx, risk.Input{
		TransferID:   uuid.New(),
		UserID:       uuid.New(),
		FromWalletID: uuid.New(),
		ToWalletID:   uuid.New(),
		Amount:       15_000_00,
		Currency:     "USD",
	})
	if err != nil || resDecline.Decision != risk.DecisionDecline || len(resDecline.Reasons) == 0 {
		t.Fatalf("over-limit transfer = (%+v, %v), want decline", resDecline, err)
	}

	// 4. Blocked user -> decline.
	resBlocked, err := engine.Evaluate(ctx, risk.Input{
		TransferID:   uuid.New(),
		UserID:       blockedUser,
		FromWalletID: uuid.New(),
		ToWalletID:   uuid.New(),
		Amount:       100_00,
		Currency:     "USD",
	})
	if err != nil || resBlocked.Decision != risk.DecisionDecline {
		t.Fatalf("blocked user = (%+v, %v), want decline", resBlocked, err)
	}
}

func TestEngine_VelocityCountAndVolume(t *testing.T) {
	t.Parallel()

	cfg := risk.DefaultConfig()
	cfg.VelocityWindow = time.Minute
	cfg.VelocityMaxCount = 3
	cfg.VelocityMaxVolume = 5_000_00
	cfg.RepeatRecipientMaxCount = 0

	engine := risk.NewEngine(cfg, risk.NewMemoryVelocityStore())
	ctx := context.Background()
	userID := uuid.New()
	fromID := uuid.New()
	now := time.Unix(1700000000, 0).UTC()

	// 3 transfers of $10.00 -> all allowed.
	for i := range 3 {
		res, err := engine.Evaluate(ctx, risk.Input{
			TransferID:   uuid.New(),
			UserID:       userID,
			FromWalletID: fromID,
			ToWalletID:   uuid.New(),
			Amount:       10_00,
			Currency:     "USD",
			Now:          now.Add(time.Duration(i) * time.Second),
		})
		if err != nil || res.Decision != risk.DecisionAllow {
			t.Fatalf("tx %d = (%+v, %v), want allow", i, res, err)
		}
	}

	// 4th transfer within 1m breaches VelocityMaxCount -> decline.
	res4, err := engine.Evaluate(ctx, risk.Input{
		TransferID:   uuid.New(),
		UserID:       userID,
		FromWalletID: fromID,
		ToWalletID:   uuid.New(),
		Amount:       10_00,
		Currency:     "USD",
		Now:          now.Add(10 * time.Second),
	})
	if err != nil || res4.Decision != risk.DecisionDecline {
		t.Fatalf("4th tx = (%+v, %v), want decline", res4, err)
	}

	// After window expires, velocity resets -> allow again.
	resAfter, err := engine.Evaluate(ctx, risk.Input{
		TransferID:   uuid.New(),
		UserID:       userID,
		FromWalletID: fromID,
		ToWalletID:   uuid.New(),
		Amount:       10_00,
		Currency:     "USD",
		Now:          now.Add(2 * time.Minute),
	})
	if err != nil || resAfter.Decision != risk.DecisionAllow {
		t.Fatalf("post-window tx = (%+v, %v), want allow", resAfter, err)
	}
}
