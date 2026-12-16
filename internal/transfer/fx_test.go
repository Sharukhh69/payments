package transfer_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sharukhh69/payment/internal/transfer"
	"github.com/sharukhh69/payment/internal/transfer/transferdb"
)

type recordingWalletClient struct {
	mu          sync.Mutex
	captureFX   bool
	targetAmt   int64
	targetCurr  string
	captureSame bool
}

func (r *recordingWalletClient) Hold(_ context.Context, _, _, _ uuid.UUID, _ int64, _ string) error {
	return nil
}

func (r *recordingWalletClient) Capture(_ context.Context, _, _ uuid.UUID) error {
	r.mu.Lock()
	r.captureSame = true
	r.mu.Unlock()
	return nil
}

func (r *recordingWalletClient) CaptureFX(_ context.Context, _, _ uuid.UUID, targetAmount int64, targetCurrency string) error {
	r.mu.Lock()
	r.captureFX = true
	r.targetAmt = targetAmount
	r.targetCurr = targetCurrency
	r.mu.Unlock()
	return nil
}

func (r *recordingWalletClient) Release(_ context.Context, _ uuid.UUID) error {
	return nil
}

func TestFXWalletClientInterface(t *testing.T) {
	t.Parallel()

	var client transfer.WalletClient = &recordingWalletClient{}
	fxClient, ok := client.(transfer.FXWalletClient)
	if !ok {
		t.Fatal("expected recordingWalletClient to implement transfer.FXWalletClient")
	}

	err := fxClient.CaptureFX(context.Background(), uuid.New(), uuid.New(), 9200, "EUR")
	if err != nil {
		t.Fatalf("CaptureFX: %v", err)
	}

	rec := client.(*recordingWalletClient)
	if !rec.captureFX || rec.targetAmt != 9200 || rec.targetCurr != "EUR" {
		t.Fatalf("unexpected captureFX call: %+v", rec)
	}

	// Ensure Transfer model carries FX fields cleanly.
	tr := transferdb.Transfer{
		ID:             uuid.New(),
		Amount:         10000,
		Currency:       "USD",
		TargetAmount:   pgtype.Int8{Int64: 9200, Valid: true},
		TargetCurrency: pgtype.Text{String: "EUR", Valid: true},
		FxRate:         pgtype.Text{String: "0.920000", Valid: true},
		FxRateMicros:   pgtype.Int8{Int64: 920000, Valid: true},
		CreatedAt:      time.Now().UTC(),
	}
	if tr.TargetAmount.Int64 != 9200 || tr.TargetCurrency.String != "EUR" {
		t.Fatalf("unexpected Transfer FX fields: %+v", tr)
	}
}
