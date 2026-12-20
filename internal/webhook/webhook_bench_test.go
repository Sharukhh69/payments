package webhook

import (
	"testing"
	"time"
)

func BenchmarkSign(b *testing.B) {
	payload := []byte(`{"id":"550e8400-e29b-41d4-a716-446655440000","type":"transfer.completed.v1","amount":12500,"currency":"USD"}`)
	ts := time.Unix(1700000000, 0).UTC()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = Sign("whsec_benchmark_secret_value", ts, payload)
	}
}

func BenchmarkVerify(b *testing.B) {
	payload := []byte(`{"id":"550e8400-e29b-41d4-a716-446655440000","type":"transfer.completed.v1","amount":12500,"currency":"USD"}`)
	ts := time.Unix(1700000000, 0).UTC()
	tsHdr, sigHdr := Sign("whsec_benchmark_secret_value", ts, payload)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := Verify("whsec_benchmark_secret_value", tsHdr, sigHdr, payload, ts.Add(10*time.Second), DefaultTimestampTolerance); err != nil {
			b.Fatal(err)
		}
	}
}
