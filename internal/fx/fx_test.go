package fx_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sharukhh69/payment/internal/fx"
)

func TestQuoteConvert_SameCurrencyAndCrossCurrency(t *testing.T) {
	t.Parallel()

	p := fx.NewStaticProvider()
	ctx := context.Background()

	// Same currency is exact identity.
	qSame, err := p.Quote(ctx, "USD", "USD")
	if err != nil {
		t.Fatalf("Quote(USD->USD): %v", err)
	}
	if qSame.FormatRate() != "1.000000" {
		t.Fatalf("FormatRate = %q, want 1.000000", qSame.FormatRate())
	}
	gotSame, err := qSame.Convert(12345)
	if err != nil || gotSame != 12345 {
		t.Fatalf("Convert(USD->USD) = (%d, %v), want (12345, nil)", gotSame, err)
	}

	// USD -> EUR (0.920000): 10000 cents ($100.00) -> 9200 cents (EUR 92.00)
	qEur, err := p.Quote(ctx, "USD", "EUR")
	if err != nil {
		t.Fatalf("Quote(USD->EUR): %v", err)
	}
	gotEur, err := qEur.Convert(100_00)
	if err != nil || gotEur != 92_00 {
		t.Fatalf("Convert(USD->EUR) = (%d, %v), want (9200, nil)", gotEur, err)
	}

	// USD -> INR (83.500000): 100 cents ($1.00) -> 8350 paise (INR 83.50)
	qInr, err := p.Quote(ctx, "USD", "INR")
	if err != nil {
		t.Fatalf("Quote(USD->INR): %v", err)
	}
	gotInr, err := qInr.Convert(1_00)
	if err != nil || gotInr != 83_50 {
		t.Fatalf("Convert(USD->INR) = (%d, %v), want (8350, nil)", gotInr, err)
	}

	// USD (2 decimals) -> JPY (0 decimals) (150.000000): 100 cents ($1.00) -> 150 yen
	qJpy, err := p.Quote(ctx, "USD", "JPY")
	if err != nil {
		t.Fatalf("Quote(USD->JPY): %v", err)
	}
	gotJpy, err := qJpy.Convert(1_00)
	if err != nil || gotJpy != 150 {
		t.Fatalf("Convert(USD->JPY) = (%d, %v), want (150, nil)", gotJpy, err)
	}

	// JPY (0 decimals) -> USD (2 decimals) (0.006667): 150 yen -> 100 cents ($1.00)
	qJpyUsd, err := p.Quote(ctx, "JPY", "USD")
	if err != nil {
		t.Fatalf("Quote(JPY->USD): %v", err)
	}
	gotUsd, err := qJpyUsd.Convert(150)
	if err != nil || gotUsd != 1_00 {
		t.Fatalf("Convert(JPY->USD) = (%d, %v), want (100, nil)", gotUsd, err)
	}
}

func TestQuoteConvert_BankersRoundingHalfEven(t *testing.T) {
	t.Parallel()

	// Rate = 0.500000 (500_000 micros):
	// 1 * 0.5 = 0.5 -> rounds to even 0 -> error (rounds to zero)
	// 3 * 0.5 = 1.5 -> rounds to even 2
	// 5 * 0.5 = 2.5 -> rounds to even 2
	// 7 * 0.5 = 3.5 -> rounds to even 4
	q := fx.Quote{
		FromCurrency: "USD",
		ToCurrency:   "EUR",
		RateMicros:   500_000,
	}
	if _, err := q.Convert(1); err == nil {
		t.Fatal("expected error when 0.5 rounds half-even to 0")
	}
	for _, tc := range []struct {
		in   int64
		want int64
	}{
		{3, 2},
		{5, 2},
		{7, 4},
	} {
		got, err := q.Convert(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("Convert(%d @ 0.5) = (%d, %v), want (%d, nil)", tc.in, got, err, tc.want)
		}
	}
}

func TestProvider_StalenessAndErrors(t *testing.T) {
	t.Parallel()

	now := time.Unix(1700000000, 0).UTC()
	p := fx.NewStaticProvider()
	p.SetClock(func() time.Time { return now })
	_ = p.SetRate("USD", "EUR", 930_000)
	p.SetMaxAge(10 * time.Minute)

	ctx := context.Background()
	if _, err := p.Quote(ctx, "USD", "EUR"); err != nil {
		t.Fatalf("fresh Quote(USD->EUR) unexpected error: %v", err)
	}

	// Advance clock past maxAge -> ErrStaleRate.
	now = now.Add(15 * time.Minute)
	if _, err := p.Quote(ctx, "USD", "EUR"); !errors.Is(err, fx.ErrStaleRate) {
		t.Fatalf("stale Quote(USD->EUR) = %v, want ErrStaleRate", err)
	}

	if _, err := p.Quote(ctx, "XXX", "USD"); !errors.Is(err, fx.ErrUnsupportedCurrency) {
		t.Fatalf("expected ErrUnsupportedCurrency, got %v", err)
	}
	if _, err := p.Quote(ctx, "USD", "XXX"); !errors.Is(err, fx.ErrUnsupportedCurrency) {
		t.Fatalf("expected ErrUnsupportedCurrency, got %v", err)
	}
	if _, err := p.Quote(ctx, "JPY", "INR"); !errors.Is(err, fx.ErrRateNotFound) {
		t.Fatalf("expected ErrRateNotFound, got %v", err)
	}
}
