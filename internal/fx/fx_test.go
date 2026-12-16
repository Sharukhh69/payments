package fx_test

import (
	"context"
	"errors"
	"testing"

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
}

func TestQuoteConvert_HalfUpRounding(t *testing.T) {
	t.Parallel()

	// 1 USD = 0.500000 EUR -> 1 cent * 0.5 = 0.5 cent -> rounds half-up to 1 cent.
	q := fx.Quote{
		FromCurrency: "USD",
		ToCurrency:   "EUR",
		RateMicros:   500_000,
	}
	got, err := q.Convert(1)
	if err != nil || got != 1 {
		t.Fatalf("Convert(1 @ 0.5) = (%d, %v), want (1, nil)", got, err)
	}

	// 1 USD = 0.499999 EUR -> 1 cent * 0.499999 = 0.499999 -> rounds to 0 -> error.
	qZero := fx.Quote{
		FromCurrency: "USD",
		ToCurrency:   "EUR",
		RateMicros:   499_999,
	}
	if _, err := qZero.Convert(1); err == nil {
		t.Fatal("expected error when converted amount rounds to zero")
	}
}

func TestProvider_Errors(t *testing.T) {
	t.Parallel()

	p := fx.NewStaticProvider()
	ctx := context.Background()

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
