package authn

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

const (
	expectedIssuer   = "payments-auth"
	expectedAudience = "payments-api"
	tokenLeeway      = 30 * time.Second
)

type userIDKey struct{}

// UserID returns the authenticated user's UUID from ctx, if present.
func UserID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(userIDKey{}).(uuid.UUID)
	return id, ok && id != uuid.Nil
}

// Verifier validates EdDSA JWT access tokens.
type Verifier struct {
	pub ed25519.PublicKey
}

// NewVerifier creates a Verifier from an Ed25519 public key.
func NewVerifier(pub ed25519.PublicKey) (*Verifier, error) {
	if len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("invalid Ed25519 public key")
	}
	return &Verifier{pub: pub}, nil
}

// ReadPublicKey reads a PKIX PEM-encoded Ed25519 public key from path.
func ReadPublicKey(path string) (ed25519.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read public key: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("invalid PEM public key")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse public key: %w", err)
	}
	pub, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("public key is not Ed25519")
	}
	return pub, nil
}

// LoadVerifier reads a PKIX PEM-encoded Ed25519 public key from path.
func LoadVerifier(path string) (*Verifier, error) {
	pub, err := ReadPublicKey(path)
	if err != nil {
		return nil, err
	}
	return NewVerifier(pub)
}

// Verify parses and validates tokenStr, returning the subject user UUID.
func (v *Verifier) Verify(tokenStr string) (uuid.UUID, error) {
	var claims jwt.RegisteredClaims
	tok, err := jwt.ParseWithClaims(
		tokenStr,
		&claims,
		func(_ *jwt.Token) (any, error) { return v.pub, nil },
		jwt.WithValidMethods([]string{"EdDSA"}),
		jwt.WithIssuer(expectedIssuer),
		jwt.WithAudience(expectedAudience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(tokenLeeway),
	)
	if err != nil || !tok.Valid {
		return uuid.Nil, apperr.ErrUnauthenticated
	}

	uid, err := uuid.Parse(claims.Subject)
	if err != nil || uid == uuid.Nil {
		return uuid.Nil, apperr.ErrUnauthenticated
	}
	return uid, nil
}

// Require returns an HTTP middleware that enforces a valid Bearer JWT.
func Require(v *Verifier) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw := r.Header.Get("Authorization")
			tokenStr, ok := strings.CutPrefix(raw, "Bearer ")
			if !ok || strings.TrimSpace(tokenStr) == "" {
				httpx.Error(w, r, apperr.ErrUnauthenticated)
				return
			}

			uid, err := v.Verify(strings.TrimSpace(tokenStr))
			if err != nil {
				httpx.Error(w, r, apperr.ErrUnauthenticated)
				return
			}

			ctx := context.WithValue(r.Context(), userIDKey{}, uid)
			ctx = logging.With(ctx, slog.String("user_id", uid.String()))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
