package fx

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
)

// RateScale is the fixed-point denominator for FX rates (10^6 = micro-units).
// For example, a rate of 0.920000 is represented as 920_000.
const RateScale int64 = 1_000_000

var (
	// ErrUnsupportedCurrency is returned when a currency code is not in the supported set.
	ErrUnsupportedCurrency = errors.New("unsupported currency")
	// ErrRateNotFound is returned when no FX rate is configured for a currency pair.
	ErrRateNotFound = errors.New("fx rate not found")
	// ErrInvalidAmount is returned when a conversion amount is not positive.
	ErrInvalidAmount = errors.New("amount must be positive")
	// ErrInvalidRate is returned when a configured FX rate is not positive.
	ErrInvalidRate = errors.New("fx rate must be positive")
)

// currencyDecimals maps each supported ISO-4217 currency to its minor-unit decimal places.
var currencyDecimals = map[string]int{
	"USD": 2,
	"EUR": 2,
	"GBP": 2,
	"INR": 2,
	"JPY": 0,
}

// IsSupported reports whether currency is a supported ISO-4217 currency code.
func IsSupported(currency string) bool {
	_, ok := currencyDecimals[currency]
	return ok
}

// Decimals returns the number of minor-unit decimal places for a supported currency.
func Decimals(currency string) (int, error) {
	dec, ok := currencyDecimals[currency]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrUnsupportedCurrency, currency)
	}
	return dec, nil
}

// Quote represents an immutable integer-scaled FX rate and conversion result.
type Quote struct {
	FromCurrency string
	ToCurrency   string
	RateMicros   int64
}

// FormatRate returns the fixed-point decimal string of RateMicros (e.g., "0.920000")
// using pure integer arithmetic with zero floating-point operations.
func (q Quote) FormatRate() string {
	whole := q.RateMicros / RateScale
	frac := q.RateMicros % RateScale
	if frac < 0 {
		frac = -frac
	}
	return fmt.Sprintf("%d.%06d", whole, frac)
}

// Convert converts sourceMinor from q.FromCurrency to q.ToCurrency using exact
// big.Int arithmetic and deterministic half-up rounding.
func (q Quote) Convert(sourceMinor int64) (int64, error) {
	if sourceMinor <= 0 {
		return 0, ErrInvalidAmount
	}
	if q.RateMicros <= 0 {
		return 0, ErrInvalidRate
	}
	fromDec, err := Decimals(q.FromCurrency)
	if err != nil {
		return 0, err
	}
	toDec, err := Decimals(q.ToCurrency)
	if err != nil {
		return 0, err
	}
	if q.FromCurrency == q.ToCurrency && q.RateMicros == RateScale {
		return sourceMinor, nil
	}

	// targetMinor = round_half_up(sourceMinor * RateMicros * 10^toDec / (RateScale * 10^fromDec))
	num := big.NewInt(sourceMinor)
	num.Mul(num, big.NewInt(q.RateMicros))
	if toDec > 0 {
		num.Mul(num, pow10(toDec))
	}

	den := big.NewInt(RateScale)
	if fromDec > 0 {
		den.Mul(den, pow10(fromDec))
	}

	// Half-up rounding for positive integers: (num + den/2) / den
	half := new(big.Int).Rsh(den, 1)
	num.Add(num, half)
	res := new(big.Int).Div(num, den)
	if !res.IsInt64() {
		return 0, fmt.Errorf("converted amount overflows int64")
	}
	out := res.Int64()
	if out <= 0 {
		return 0, fmt.Errorf("converted amount rounds to zero")
	}
	return out, nil
}

func pow10(n int) *big.Int {
	if n <= 0 {
		return big.NewInt(1)
	}
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

// Pair identifies a directional currency pair.
type Pair struct {
	From string
	To   string
}

// Provider supplies FX quotes for currency pairs.
type Provider interface {
	Quote(ctx context.Context, fromCurrency, toCurrency string) (Quote, error)
}

// StaticProvider is a deterministic, thread-safe in-memory FX rate provider.
type StaticProvider struct {
	mu    sync.RWMutex
	rates map[Pair]int64
}

// DefaultRatesMicros returns deterministic baseline FX rates (scaled by 10^6)
// for supported currency pairs.
func DefaultRatesMicros() map[Pair]int64 {
	return map[Pair]int64{
		{From: "USD", To: "EUR"}: 920_000,     // 1 USD = 0.920000 EUR
		{From: "EUR", To: "USD"}: 1_086_957,   // 1 EUR = 1.086957 USD
		{From: "USD", To: "GBP"}: 790_000,     // 1 USD = 0.790000 GBP
		{From: "GBP", To: "USD"}: 1_265_823,   // 1 GBP = 1.265823 USD
		{From: "USD", To: "INR"}: 83_500_000,  // 1 USD = 83.500000 INR
		{From: "INR", To: "USD"}: 11_976,      // 1 INR = 0.011976 USD
		{From: "USD", To: "JPY"}: 150_000_000, // 1 USD = 150.000000 JPY
		{From: "JPY", To: "USD"}: 6_667,       // 1 JPY = 0.006667 USD
		{From: "EUR", To: "GBP"}: 858_696,     // 1 EUR = 0.858696 GBP
		{From: "GBP", To: "EUR"}: 1_164_557,   // 1 GBP = 1.164557 EUR
		{From: "EUR", To: "INR"}: 90_760_870,  // 1 EUR = 90.760870 INR
		{From: "INR", To: "EUR"}: 11_018,      // 1 INR = 0.011018 EUR
		{From: "GBP", To: "INR"}: 105_696_203, // 1 GBP = 105.696203 INR
		{From: "INR", To: "GBP"}: 9_461,       // 1 INR = 0.009461 GBP
	}
}

// NewStaticProvider creates a StaticProvider initialized with DefaultRatesMicros
// and any optional override rates.
func NewStaticProvider(overrides ...map[Pair]int64) *StaticProvider {
	rates := DefaultRatesMicros()
	for _, m := range overrides {
		for k, v := range m {
			rates[Pair{
				From: strings.ToUpper(strings.TrimSpace(k.From)),
				To:   strings.ToUpper(strings.TrimSpace(k.To)),
			}] = v
		}
	}
	return &StaticProvider{rates: rates}
}

// SetRate sets or overrides the micro-scaled rate for from->to.
func (p *StaticProvider) SetRate(fromCurrency, toCurrency string, rateMicros int64) error {
	if !IsSupported(fromCurrency) {
		return fmt.Errorf("%w: %q", ErrUnsupportedCurrency, fromCurrency)
	}
	if !IsSupported(toCurrency) {
		return fmt.Errorf("%w: %q", ErrUnsupportedCurrency, toCurrency)
	}
	if rateMicros <= 0 {
		return ErrInvalidRate
	}
	p.mu.Lock()
	p.rates[Pair{From: fromCurrency, To: toCurrency}] = rateMicros
	p.mu.Unlock()
	return nil
}

// Quote returns the FX quote for fromCurrency -> toCurrency.
func (p *StaticProvider) Quote(_ context.Context, fromCurrency, toCurrency string) (Quote, error) {
	if !IsSupported(fromCurrency) {
		return Quote{}, fmt.Errorf("%w: %q", ErrUnsupportedCurrency, fromCurrency)
	}
	if !IsSupported(toCurrency) {
		return Quote{}, fmt.Errorf("%w: %q", ErrUnsupportedCurrency, toCurrency)
	}
	if fromCurrency == toCurrency {
		return Quote{
			FromCurrency: fromCurrency,
			ToCurrency:   toCurrency,
			RateMicros:   RateScale,
		}, nil
	}

	p.mu.RLock()
	rate, ok := p.rates[Pair{From: fromCurrency, To: toCurrency}]
	p.mu.RUnlock()
	if !ok {
		return Quote{}, fmt.Errorf("%w: %s->%s", ErrRateNotFound, fromCurrency, toCurrency)
	}
	return Quote{
		FromCurrency: fromCurrency,
		ToCurrency:   toCurrency,
		RateMicros:   rate,
	}, nil
}
