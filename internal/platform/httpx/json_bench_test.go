package httpx

import (
	"net/http/httptest"
	"testing"
)

func BenchmarkWriteJSON(b *testing.B) {
	payload := map[string]any{
		"id":       "550e8400-e29b-41d4-a716-446655440000",
		"status":   "completed",
		"amount":   int64(12500),
		"currency": "USD",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		if err := WriteJSON(rec, 200, payload); err != nil {
			b.Fatal(err)
		}
	}
}
