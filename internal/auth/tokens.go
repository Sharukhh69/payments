package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	TokenIssuerName   = "payments-auth"
	TokenAudienceName = "payments-api"
)

// TokenIssuer signs short-lived EdDSA access tokens.
type TokenIssuer struct {
	priv ed25519.PrivateKey
	kid  string
	ttl  time.Duration
}

// LoadPrivateKey reads a PKCS#8 PEM-encoded Ed25519 private key from path.
func LoadPrivateKey(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read private key: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("invalid PEM private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not Ed25519")
	}
	return priv, nil
}

// KeyID computes the key ID as the hex-encoded first 8 bytes of SHA-256(PKIX(pub)).
func KeyID(pub ed25519.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", fmt.Errorf("marshal public key: %w", err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:8]), nil
}

// NewTokenIssuer constructs a TokenIssuer for priv and access token ttl.
func NewTokenIssuer(priv ed25519.PrivateKey, ttl time.Duration) (*TokenIssuer, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid Ed25519 private key")
	}
	pub := priv.Public().(ed25519.PublicKey)
	kid, err := KeyID(pub)
	if err != nil {
		return nil, err
	}
	return &TokenIssuer{
		priv: priv,
		kid:  kid,
		ttl:  ttl,
	}, nil
}

// IssueAccessToken signs a new EdDSA JWT for userID.
func (ti *TokenIssuer) IssueAccessToken(userID uuid.UUID) (string, error) {
	now := time.Now().UTC()
	claims := jwt.RegisteredClaims{
		Issuer:    TokenIssuerName,
		Audience:  jwt.ClaimStrings{TokenAudienceName},
		Subject:   userID.String(),
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(ti.ttl)),
	}

	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	tok.Header["kid"] = ti.kid
	return tok.SignedString(ti.priv)
}

// TTLSeconds returns the access token lifetime in whole seconds.
func (ti *TokenIssuer) TTLSeconds() int64 {
	return int64(ti.ttl.Seconds())
}

// NewRefreshToken generates a 32-byte random URL-safe refresh token and its SHA-256 hash.
func NewRefreshToken() (raw string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, fmt.Errorf("generate refresh token: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, HashRefreshToken(raw), nil
}

// HashRefreshToken returns the SHA-256 digest of a raw refresh token.
func HashRefreshToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}
