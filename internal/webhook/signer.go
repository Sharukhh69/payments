package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// HeaderWebhookID identifies the unique delivery attempt/record.
	HeaderWebhookID = "X-Webhook-ID"
	// HeaderWebhookEvent identifies the domain event type.
	HeaderWebhookEvent = "X-Webhook-Event"
	// HeaderSignatureTimestamp carries the Unix epoch seconds used in the signature.
	HeaderSignatureTimestamp = "X-Signature-Timestamp"
	// HeaderSignatureHMAC carries the hex-encoded HMAC-SHA256 signature ("sha256=<hex>").
	HeaderSignatureHMAC = "X-Signature-HMAC-SHA256"

	// DefaultTimestampTolerance is the default replay-protection window.
	DefaultTimestampTolerance = 5 * time.Minute

	signaturePrefix = "sha256="
)

var (
	// ErrMissingSignature is returned when timestamp or signature headers are absent.
	ErrMissingSignature = errors.New("missing webhook signature headers")
	// ErrInvalidTimestamp is returned when X-Signature-Timestamp is not a valid Unix integer.
	ErrInvalidTimestamp = errors.New("invalid webhook signature timestamp")
	// ErrTimestampExpired is returned when the signature timestamp is outside the allowed tolerance.
	ErrTimestampExpired = errors.New("webhook signature timestamp outside tolerance")
	// ErrInvalidSignature is returned when HMAC-SHA256 verification fails.
	ErrInvalidSignature = errors.New("invalid webhook signature")
)

// Sign computes the Unix timestamp header and HMAC-SHA256 signature header
// over the canonical string "<unix_seconds>.<payload>".
func Sign(secret string, ts time.Time, payload []byte) (timestampHeader string, signatureHeader string) {
	timestampHeader = strconv.FormatInt(ts.UTC().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestampHeader))
	mac.Write([]byte{'.'})
	mac.Write(payload)
	signatureHeader = signaturePrefix + hex.EncodeToString(mac.Sum(nil))
	return timestampHeader, signatureHeader
}

// Verify validates a webhook delivery's timestamp against tolerance and checks
// the HMAC-SHA256 signature in constant time.
func Verify(
	secret string,
	timestampHeader string,
	signatureHeader string,
	payload []byte,
	now time.Time,
	tolerance time.Duration,
) error {
	timestampHeader = strings.TrimSpace(timestampHeader)
	signatureHeader = strings.TrimSpace(signatureHeader)
	if timestampHeader == "" || signatureHeader == "" {
		return ErrMissingSignature
	}

	unixSec, err := strconv.ParseInt(timestampHeader, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidTimestamp, err)
	}

	if tolerance <= 0 {
		tolerance = DefaultTimestampTolerance
	}
	delta := now.UTC().Unix() - unixSec
	if delta < 0 {
		delta = -delta
	}
	if delta > int64(tolerance.Seconds()) {
		return ErrTimestampExpired
	}

	if !strings.HasPrefix(signatureHeader, signaturePrefix) {
		return ErrInvalidSignature
	}
	gotHex := strings.TrimPrefix(signatureHeader, signaturePrefix)
	gotMAC, err := hex.DecodeString(gotHex)
	if err != nil {
		return ErrInvalidSignature
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestampHeader))
	mac.Write([]byte{'.'})
	mac.Write(payload)
	expectedMAC := mac.Sum(nil)

	if !hmac.Equal(gotMAC, expectedMAC) {
		return ErrInvalidSignature
	}
	return nil
}
