package authn_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/platform/authn"
)

func testKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return pub, priv
}

func TestVerifierRejectsForgeriesAndAcceptsValidToken(t *testing.T) {
	t.Parallel()

	pub, priv := testKeyPair(t)
	verifier, err := authn.NewVerifier(pub)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	issuer, err := auth.NewTokenIssuer(priv, 15*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenIssuer: %v", err)
	}

	userID := uuid.New()
	validTok, err := issuer.IssueAccessToken(userID)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}

	gotID, err := verifier.Verify(validTok)
	if err != nil || gotID != userID {
		t.Fatalf("Verify(valid) = %v, %v; want %v, nil", gotID, err, userID)
	}

	now := time.Now().UTC()
	baseClaims := func() jwt.RegisteredClaims {
		return jwt.RegisteredClaims{
			Issuer:    auth.TokenIssuerName,
			Audience:  jwt.ClaimStrings{auth.TokenAudienceName},
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
		}
	}

	// 1. alg: none forgery
	noneTok, err := jwt.NewWithClaims(jwt.SigningMethodNone, baseClaims()).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("sign alg=none: %v", err)
	}
	if _, err := verifier.Verify(noneTok); err == nil {
		t.Fatal("expected alg=none token to be rejected")
	}

	// 2. HS256 key-confusion attack using PKIX public key bytes as HMAC secret
	pubDER, _ := x509.MarshalPKIXPublicKey(pub)
	hsTok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, baseClaims()).SignedString(pubDER)
	if err != nil {
		t.Fatalf("sign HS256: %v", err)
	}
	if _, err := verifier.Verify(hsTok); err == nil {
		t.Fatal("expected HS256 key-confusion token to be rejected")
	}

	// 3. Wrong issuer
	wrongIss := baseClaims()
	wrongIss.Issuer = "evil-auth"
	wrongIssTok, _ := jwt.NewWithClaims(jwt.SigningMethodEdDSA, wrongIss).SignedString(priv)
	if _, err := verifier.Verify(wrongIssTok); err == nil {
		t.Fatal("expected wrong issuer token to be rejected")
	}

	// 4. Wrong audience
	wrongAud := baseClaims()
	wrongAud.Audience = jwt.ClaimStrings{"other-api"}
	wrongAudTok, _ := jwt.NewWithClaims(jwt.SigningMethodEdDSA, wrongAud).SignedString(priv)
	if _, err := verifier.Verify(wrongAudTok); err == nil {
		t.Fatal("expected wrong audience token to be rejected")
	}

	// 5. Expired beyond 30s leeway
	expired := baseClaims()
	expired.ExpiresAt = jwt.NewNumericDate(now.Add(-2 * time.Minute))
	expiredTok, _ := jwt.NewWithClaims(jwt.SigningMethodEdDSA, expired).SignedString(priv)
	if _, err := verifier.Verify(expiredTok); err == nil {
		t.Fatal("expected expired token to be rejected")
	}
}

func TestRequireMiddleware(t *testing.T) {
	t.Parallel()

	pub, priv := testKeyPair(t)
	verifier, _ := authn.NewVerifier(pub)
	issuer, _ := auth.NewTokenIssuer(priv, 15*time.Minute)
	userID := uuid.New()
	tok, _ := issuer.IssueAccessToken(userID)

	var gotCtxID uuid.UUID
	protected := authn.Require(verifier)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCtxID, _ = authn.UserID(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	// Missing Authorization -> 401 + WWW-Authenticate: Bearer
	recNoAuth := httptest.NewRecorder()
	protected.ServeHTTP(recNoAuth, httptest.NewRequest(http.MethodGet, "/me", nil))
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d, want 401", recNoAuth.Code)
	}
	if recNoAuth.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", recNoAuth.Header().Get("WWW-Authenticate"))
	}

	// Valid Bearer token -> 200 and user_id in ctx
	reqOK := httptest.NewRequest(http.MethodGet, "/me", nil)
	reqOK.Header.Set("Authorization", "Bearer "+tok)
	recOK := httptest.NewRecorder()
	protected.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK || gotCtxID != userID {
		t.Fatalf("status=%d gotCtxID=%v, want 200 and %v", recOK.Code, gotCtxID, userID)
	}
}
