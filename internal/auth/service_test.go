package auth_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/postgres"
)

func setupAuthService(t *testing.T) (*auth.Service, *authn.Verifier, *bytes.Buffer) {
	t.Helper()

	dsn := os.Getenv("AUTH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("AUTH_TEST_DATABASE_URL not set")
	}

	ctx := context.Background()
	pool, err := postgres.NewPool(ctx, dsn, 10)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	issuer, err := auth.NewTokenIssuer(priv, 15*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenIssuer: %v", err)
	}
	verifier, err := authn.NewVerifier(pub)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	var logBuf bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "auth-test",
		Level:   slog.LevelWarn,
		Format:  "json",
		Out:     &logBuf,
	})

	svc := auth.NewService(pool, auth.NewPasswordHasher(), issuer, 720*time.Hour, logger)
	return svc, verifier, &logBuf
}

func TestAuthRegisterLoginMe(t *testing.T) {
	svc, verifier, _ := setupAuthService(t)
	ctx := context.Background()

	email := "alice-" + uuid.NewString() + "@example.com"
	password := "super-secret-passphrase-123"

	user, err := svc.Register(ctx, email, password)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if user.Email != email || user.ID == uuid.Nil {
		t.Fatalf("unexpected user: %+v", user)
	}

	// Duplicate email -> ErrConflict (case-insensitive via citext)
	if _, err := svc.Register(ctx, strings.ToUpper(email), password); !errors.Is(err, apperr.ErrConflict) {
		t.Fatalf("duplicate Register err = %v, want ErrConflict", err)
	}

	// Wrong password -> ErrUnauthenticated
	if _, err := svc.Login(ctx, email, "wrong-password-123"); !errors.Is(err, apperr.ErrUnauthenticated) {
		t.Fatalf("wrong password Login err = %v, want ErrUnauthenticated", err)
	}

	// Missing email -> ErrUnauthenticated
	if _, err := svc.Login(ctx, "nobody-"+uuid.NewString()+"@example.com", password); !errors.Is(err, apperr.ErrUnauthenticated) {
		t.Fatalf("missing email Login err = %v, want ErrUnauthenticated", err)
	}

	// Valid login -> valid JWT + refresh token
	pair, err := svc.Login(ctx, email, password)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	uid, err := verifier.Verify(pair.AccessToken)
	if err != nil || uid != user.ID {
		t.Fatalf("Verify = %v, %v; want %v, nil", uid, err, user.ID)
	}

	me, err := svc.Me(ctx, uid)
	if err != nil || me.ID != user.ID || me.Email != email {
		t.Fatalf("Me = %+v, %v", me, err)
	}
}

func TestAuthRefreshRotationAndStolenTokenRevocation(t *testing.T) {
	svc, verifier, logBuf := setupAuthService(t)
	ctx := context.Background()

	email := "bob-" + uuid.NewString() + "@example.com"
	password := "another-strong-passphrase-456"

	user, err := svc.Register(ctx, email, password)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	pair1, err := svc.Login(ctx, email, password)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	// Normal rotation: pair1.RefreshToken -> pair2
	pair2, err := svc.Refresh(ctx, pair1.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh(1): %v", err)
	}
	if pair2.RefreshToken == pair1.RefreshToken {
		t.Fatal("expected new refresh token on rotation")
	}
	if uid, err := verifier.Verify(pair2.AccessToken); err != nil || uid != user.ID {
		t.Fatalf("Verify(pair2) = %v, %v", uid, err)
	}

	// Thief replays already-rotated pair1.RefreshToken -> 401 and revokes entire family
	if _, err := svc.Refresh(ctx, pair1.RefreshToken); !errors.Is(err, apperr.ErrUnauthenticated) {
		t.Fatalf("reused Refresh err = %v, want ErrUnauthenticated", err)
	}
	if !strings.Contains(logBuf.String(), "refresh token reuse detected") {
		t.Errorf("expected reuse warning in logs, got: %s", logBuf.String())
	}

	// Legitimate child token pair2.RefreshToken is now also revoked!
	if _, err := svc.Refresh(ctx, pair2.RefreshToken); !errors.Is(err, apperr.ErrUnauthenticated) {
		t.Fatalf("revoked family child Refresh err = %v, want ErrUnauthenticated", err)
	}
}

func TestAuthLogoutRevokesFamily(t *testing.T) {
	svc, _, _ := setupAuthService(t)
	ctx := context.Background()

	email := "carol-" + uuid.NewString() + "@example.com"
	password := "carol-strong-passphrase-789"

	if _, err := svc.Register(ctx, email, password); err != nil {
		t.Fatalf("Register: %v", err)
	}

	pair, err := svc.Login(ctx, email, password)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	if err := svc.Logout(ctx, pair.RefreshToken); err != nil {
		t.Fatalf("Logout: %v", err)
	}

	if _, err := svc.Refresh(ctx, pair.RefreshToken); !errors.Is(err, apperr.ErrUnauthenticated) {
		t.Fatalf("Refresh after Logout err = %v, want ErrUnauthenticated", err)
	}
}
