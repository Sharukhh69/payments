package idempotency

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sharukhh69/payment/internal/platform/httpx"
)

const headerName = "Idempotency-Key"

// Key identifies an idempotent request and its SHA-256 request fingerprint.
type Key struct {
	Scope       string
	Value       string
	Fingerprint []byte
}

// NewKey reads the Idempotency-Key header (1-255 chars) and computes a SHA-256
// fingerprint over the HTTP method, URL path, and canonical re-marshaled body.
func NewKey(r *http.Request, scope string, decodedBody any) (Key, error) {
	val := r.Header.Get(headerName)
	if len(val) == 0 || len(val) > 255 {
		return Key{}, httpx.NewError(
			http.StatusBadRequest,
			"idempotency_key_required",
			"Idempotency-Key header is required and must be 1-255 characters",
		)
	}

	canonical, err := json.Marshal(decodedBody)
	if err != nil {
		return Key{}, fmt.Errorf("marshal canonical body: %w", err)
	}

	h := sha256.New()
	h.Write([]byte(r.Method))
	h.Write([]byte{0})
	h.Write([]byte(r.URL.Path))
	h.Write([]byte{0})
	h.Write(canonical)

	return Key{
		Scope:       scope,
		Value:       val,
		Fingerprint: h.Sum(nil),
	}, nil
}

// Response represents a stored or freshly produced idempotent HTTP response.
type Response struct {
	StatusCode int
	Body       []byte
	Replayed   bool
}

// JSON marshals val into a Response with the given HTTP status code.
func JSON(status int, val any) (Response, error) {
	body, err := json.Marshal(val)
	if err != nil {
		return Response{}, fmt.Errorf("marshal idempotent response: %w", err)
	}
	return Response{
		StatusCode: status,
		Body:       append(body, '\n'),
	}, nil
}

// Write writes the Response to w, setting Idempotent-Replayed: true on replays.
func (res Response) Write(w http.ResponseWriter) error {
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	_, err := w.Write(res.Body)
	return err
}
