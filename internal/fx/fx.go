package fx

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"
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
	// ErrStaleRate is returned when a fetched FX rate exceeds the configured max age.
	ErrStaleRate = errors.New("fx rate is stale")
)

// CurrencyInfo describes a supported ISO-4217 currency and its minor-unit precision.
type CurrencyInfo struct {
	Code     string `json:"code"`
	Name     string `json:"name"`
	Decimals int    `json:"decimals"`
}

var supportedCurrencies = map[string]CurrencyInfo{
	"USD": {Code: "USD", Name: "US Dollar", Decimals: 2},
	"EUR": {Code: "EUR", Name: "Euro", Decimals: 2},
	"GBP": {Code: "GBP", Name: "British Pound", Decimals: 2},
	"INR": {Code: "INR", Name: "Indian Rupee", Decimals: 2},
	"JPY": {Code: "JPY", Name: "Japanese Yen", Decimals: 0},
}

// IsSupported reports whether currency is a supported ISO-4217 currency code.
func IsSupported(currency string) bool {
	_, ok := supportedCurrencies[currency]
	return ok
}

// LookupCurrency returns metadata for a supported currency code.
func LookupCurrency(currency string) (CurrencyInfo, error) {
	info, ok := supportedCurrencies[currency]
	if !ok {
		return CurrencyInfo{}, fmt.Errorf("%w: %q", ErrUnsupportedCurrency, currency)
	}
	return info, nil
}

// AllCurrencies returns all supported currencies sorted by ISO code.
func AllCurrencies() []CurrencyInfo {
	out := make([]CurrencyInfo, 0, len(supportedCurrencies))
	for _, info := range supportedCurrencies {
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Code < out[j].Code
	})
	return out
}

// Decimals returns the number of minor-unit decimal places for a supported currency.
func Decimals(currency string) (int, error) {
	info, ok := supportedCurrencies[currency]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrUnsupportedCurrency, currency)
	}
	return info.Decimals, nil
}

// Quote represents an immutable integer-scaled FX rate and conversion metadata.
type Quote struct {
	FromCurrency string    `json:"from_currency"`
	ToCurrency   string    `json:"to_currency"`
	RateMicros   int64     `json:"rate_micros"`
	Source       string    `json:"source"`
	QuotedAt     time.Time `json:"quoted_at"`
}

// IsStale reports whether the quote's QuotedAt timestamp is older than maxAge relative to now.
func (q Quote) IsStale(now time.Time, maxAge time.Duration) bool {
	if maxAge <= 0 || q.QuotedAt.IsZero() {
		return false
	}
	return now.Sub(q.QuotedAt) > maxAge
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
// big.Int arithmetic and deterministic round-half-even (banker's rounding).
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

	// targetMinor = round_half_even(sourceMinor * RateMicros * 10^toDec / (RateScale * 10^fromDec))
	num := big.NewInt(sourceMinor)
	num.Mul(num, big.NewInt(q.RateMicros))
	if toDec > 0 {
		num.Mul(num, pow10(toDec))
	}

	den := big.NewInt(RateScale)
	if fromDec > 0 {
		den.Mul(den, pow10(fromDec))
	}

	res := roundHalfEven(num, den)
	if !res.IsInt64() {
		return 0, fmt.Errorf("converted amount overflows int64")
	}
	out := res.Int64()
	if out <= 0 {
		return 0, fmt.Errorf("converted amount rounds to zero")
	}
	return out, nil
}

// roundHalfEven divides positive num by positive den using banker's rounding.
func roundHalfEven(num, den *big.Int) *big.Int {
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	twiceRem := new(big.Int).Lsh(rem, 1)
	cmp := twiceRem.Cmp(den)
	if cmp > 0 || (cmp == 0 && q.Bit(0) == 1) {
		q.Add(q, big.NewInt(1))
	}
	return q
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

type rateEntry struct {
	rateMicros int64
	source     string
	fetchedAt  time.Time
}

// StaticProvider is a deterministic, thread-safe in-memory FX rate provider.
type StaticProvider struct {
	mu     sync.RWMutex
	rates  map[Pair]rateEntry
	maxAge time.Duration
	now    func() time.Time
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
		{From: "EUR", To: "JPY"}: 163_043_478, // 1 EUR = 163.043478 JPY
		{From: "JPY", To: "EUR"}: 6_133,       // 1 JPY = 0.006133 EUR
		{From: "GBP", To: "JPY"}: 189_873_418, // 1 GBP = 189.873418 JPY
		{From: "JPY", To: "GBP"}: 5_267,       // 1 JPY = 0.005267 GBP
	}
}

// NewStaticProvider creates a StaticProvider initialized with DefaultRatesMicros
// and any optional override rates.
func NewStaticProvider(overrides ...map[Pair]int64) *StaticProvider {
	now := time.Now().UTC()
	entries := make(map[Pair]rateEntry)
	for k, v := range DefaultRatesMicros() {
		entries[k] = rateEntry{
			rateMicros: v,
			source:     "static",
			fetchedAt:  now,
		}
	}
	for _, m := range overrides {
		for k, v := range m {
			entries[Pair{
				From: strings.ToUpper(strings.TrimSpace(k.From)),
				To:   strings.ToUpper(strings.TrimSpace(k.To)),
			}] = rateEntry{
				rateMicros: v,
				source:     "override",
				fetchedAt:  now,
			}
		}
	}
	return &StaticProvider{
		rates: entries,
		now:   func() time.Time { return time.Now().UTC() },
	}
}

// SetClock overrides the clock used for staleness checks and quote timestamps.
func (p *StaticProvider) SetClock(now func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now != nil {
		p.now = now
	}
}

// SetMaxAge configures the maximum allowed age for a rate before Quote returns ErrStaleRate.
func (p *StaticProvider) SetMaxAge(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxAge = d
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
	p.rates[Pair{From: fromCurrency, To: toCurrency}] = rateEntry{
		rateMicros: rateMicros,
		source:     "override",
		fetchedAt:  p.now(),
	}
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

	p.mu.RLock()
	now := p.now()
	maxAge := p.maxAge
	if fromCurrency == toCurrency {
		p.mu.RUnlock()
		return Quote{
			FromCurrency: fromCurrency,
			ToCurrency:   toCurrency,
			RateMicros:   RateScale,
			Source:       "identity",
			QuotedAt:     now,
		}, nil
	}
	entry, ok := p.rates[Pair{From: fromCurrency, To: toCurrency}]
	p.mu.RUnlock()

	if !ok {
		return Quote{}, fmt.Errorf("%w: %s->%s", ErrRateNotFound, fromCurrency, toCurrency)
	}
	q := Quote{
		FromCurrency: fromCurrency,
		ToCurrency:   toCurrency,
		RateMicros:   entry.rateMicros,
		Source:       entry.source,
		QuotedAt:     entry.fetchedAt,
	}
	if q.IsStale(now, maxAge) {
		return Quote{}, fmt.Errorf("%w: %s->%s", ErrStaleRate, fromCurrency, toCurrency)
	}
	return q, nil
}

// ListQuotes returns all configured directional FX quotes sorted by pair.
func (p *StaticProvider) ListQuotes(_ context.Context) []Quote {
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make([]Quote, 0, len(p.rates))
	for pair, entry := range p.rates {
		out = append(out, Quote{
			FromCurrency: pair.From,
			ToCurrency:   pair.To,
			RateMicros:   entry.rateMicros,
			Source:       entry.source,
			QuotedAt:     entry.fetchedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FromCurrency == out[j].FromCurrency {
			return out[i].ToCurrency < out[j].ToCurrency
		}
		return out[i].FromCurrency < out[j].FromCurrency
	})
	return out
}
