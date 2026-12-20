package risk

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func BenchmarkRiskEvaluate(b *testing.B) {
	engine := NewEngine(DefaultConfig(), NewMemoryVelocityStore())
	ctx := context.Background()
	now := time.Now().UTC()
	created := now.Add(-48 * time.Hour)
	in := Input{
		TransferID:       uuid.New(),
		UserID:           uuid.New(),
		FromWalletID:     uuid.New(),
		ToWalletID:       uuid.New(),
		Amount:           5_000,
		Currency:         "USD",
		IdempotencyKey:   "bench-key",
		AccountCreatedAt: &created,
		Now:              now,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := engine.Evaluate(ctx, in); err != nil {
			b.Fatal(err)
		}
	}
}
