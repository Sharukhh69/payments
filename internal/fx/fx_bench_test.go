package fx

import "testing"

func BenchmarkQuoteConvert(b *testing.B) {
	q := Quote{
		FromCurrency: "USD",
		ToCurrency:   "EUR",
		RateMicros:   923456,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := q.Convert(125_00); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQuoteConvertJPY(b *testing.B) {
	q := Quote{
		FromCurrency: "USD",
		ToCurrency:   "JPY",
		RateMicros:   154_250_000,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := q.Convert(125_00); err != nil {
			b.Fatal(err)
		}
	}
}
