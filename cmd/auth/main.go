package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/postgres"
)

var version = "dev"

func main() {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration:\n%v\n", err)
		os.Exit(1)
	}

	logger := logging.New(logging.Options{
		Service: "auth",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})

	privKey, err := auth.LoadPrivateKey(cfg.JWTPrivateKeyFile)
	if err != nil {
		logger.Error("failed to load jwt private key", "err", err, "path", cfg.JWTPrivateKeyFile)
		os.Exit(1)
	}

	issuer, err := auth.NewTokenIssuer(privKey, cfg.AccessTokenTTL)
	if err != nil {
		logger.Error("failed to initialize token issuer", "err", err)
		os.Exit(1)
	}

	verifier, err := authn.NewVerifier(privKey.Public().(ed25519.PublicKey))
	if err != nil {
		logger.Error("failed to initialize token verifier", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		logger.Error("failed to connect to postgres", "err", err)
		os.Exit(1)
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_ = httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := pool.Ping(pingCtx); err != nil {
			logger.WarnContext(r.Context(), "readiness check failed", "err", err)
			_ = httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}

		_ = httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	hasher := auth.NewPasswordHasher()
	svc := auth.NewService(pool, hasher, issuer, cfg.RefreshTokenTTL, logger)
	auth.NewHandler(svc, verifier).RegisterRoutes(mux)

	mux.HandleFunc("/", httpx.NotFound)

	handler := httpx.Chain(
		mux,
		httpx.RequestID,
		httpx.AccessLog(logger),
		httpx.Recover(logger),
	)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("auth service listening", "addr", srv.Addr, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()

	logger.Info("shutting down gracefully")

	shutdownCtx, cancel := context.WithTimeout(
		context.Background(),
		cfg.ShutdownTimeout,
	)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown failed", "err", err)
	}

	pool.Close()
	logger.Info("server stopped")
}
