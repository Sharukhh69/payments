package config_test

import (
	"testing"

	"github.com/sharukhh69/payment/internal/platform/config"
)

func TestGRPCTLSConfig(t *testing.T) {
	// Default disabled.
	env := config.New(mapLookup(map[string]string{}))
	cfg := env.GRPCTLS()
	if err := env.Err(); err != nil {
		t.Fatalf("unexpected error when disabled: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("expected Enabled=false by default")
	}

	// Enabled without cert/key/CA must fail validation.
	envMissing := config.New(mapLookup(map[string]string{
		"GRPC_TLS_ENABLED": "true",
	}))
	_ = envMissing.GRPCTLS()
	if err := envMissing.Err(); err == nil {
		t.Fatal("expected validation error when GRPC_TLS_ENABLED=true and files missing")
	}

	// Enabled with all files set succeeds.
	envValid := config.New(mapLookup(map[string]string{
		"GRPC_TLS_ENABLED":   "true",
		"GRPC_TLS_CERT_FILE": "certs/wallet.crt",
		"GRPC_TLS_KEY_FILE":  "certs/wallet.key",
		"GRPC_TLS_CA_FILE":   "certs/ca.crt",
	}))
	valid := envValid.GRPCTLS()
	if err := envValid.Err(); err != nil {
		t.Fatalf("unexpected error for valid config: %v", err)
	}
	if !valid.Enabled || valid.CertFile != "certs/wallet.crt" || valid.KeyFile != "certs/wallet.key" || valid.CAFile != "certs/ca.crt" {
		t.Fatalf("unexpected config: %+v", valid)
	}
}
