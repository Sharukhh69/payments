package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sharukhh69/payment/internal/auth"
)

func TestPasswordHasherPHCAndVerify(t *testing.T) {
	t.Parallel()

	hasher := auth.NewPasswordHasher()
	ctx := context.Background()

	hash, err := hasher.Hash(ctx, "correct horse battery staple")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("unexpected PHC format: %s", hash)
	}

	ok, err := hasher.Verify(ctx, "correct horse battery staple", hash)
	if err != nil || !ok {
		t.Fatalf("Verify(valid) = %v, %v; want true, nil", ok, err)
	}

	ok, err = hasher.Verify(ctx, "wrong password", hash)
	if err != nil || ok {
		t.Fatalf("Verify(invalid) = %v, %v; want false, nil", ok, err)
	}
}

func TestPasswordHasherRespectsContextCancellation(t *testing.T) {
	t.Parallel()

	hasher := auth.NewPasswordHasher()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := hasher.Hash(ctx, "some-password-123"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
