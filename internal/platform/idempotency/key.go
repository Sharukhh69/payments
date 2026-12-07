package idempotency

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sharukhh69/payment/internal/platform/httpx"
)

const headerName = "Idempotency-Key"

// ErrKeyRequired is returned when the Idempotency-Key is missing or invalid.
var ErrKeyRequired = httpx.NewError(
	http.StatusBadRequest,
	"idempotency_key_required",
	"Idempotency-Key header is required and must be 1-255 characters",
)

// Key identifies an idempotent request and its SHA-256 request fingerprint.
type Key struct {
	Scope       string
	Value       string
	Fingerprint []byte
}

// NewKey reads the Idempotency-Key header (1-255 chars) and computes a SHA-256
// fingerprint over the HTTP method, URL path, and canonical re-marshaled body.
func NewKey(r *http.Request, scope string, decodedBody any) (Key, error) {
	canonical, err := json.Marshal(decodedBody)
	if err != nil {
		return Key{}, fmt.Errorf("marshal canonical body: %w", err)
	}
	return NewKeyFromBytes(scope, r.Header.Get(headerName), r.Method, r.URL.Path, canonical)
}

// NewKeyFromBytes validates val (1-255 chars) and computes a SHA-256 fingerprint
// over method, path, and pre-serialized deterministic payload bytes.
func NewKeyFromBytes(scope, val, method, path string, payload []byte) (Key, error) {
	if len(val) == 0 || len(val) > 255 {
		return Key{}, ErrKeyRequired
	}

	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write(payload)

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
