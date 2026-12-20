package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	authv1 "github.com/sharukhh69/payment/gen/auth/v1"
	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/platform/pprof"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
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

	tp, err := telemetry.Init(ctx, telemetry.Options{
		ServiceName:    "auth",
		ServiceVersion: version,
		Environment:    cfg.Env,
		Enabled:        cfg.Telemetry.Enabled,
		Endpoint:       cfg.Telemetry.Endpoint,
		Protocol:       cfg.Telemetry.Protocol,
		Insecure:       cfg.Telemetry.Insecure,
		SampleRate:     cfg.Telemetry.SampleRate,
	})
	if err != nil {
		logger.Error("failed to initialize telemetry", "err", err)
		os.Exit(1)
	}

	pprofSrv := pprof.Start(cfg.Pprof.Enabled, cfg.Pprof.Addr, logger)
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		_ = pprofSrv.Shutdown(shutCtx)
	}()

	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		logger.Error("failed to connect to postgres", "err", err)
		os.Exit(1)
	}

	reg := metrics.NewRegistry("auth")
	mux := http.NewServeMux()

	mux.Handle("GET /metrics", reg.Handler())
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
		httpx.Tracing("auth"),
		reg.HTTPMiddleware(),
		httpx.AccessLog(logger),
		httpx.Recover(logger),
	)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	grpcLis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		logger.Error("failed to listen grpc", "addr", cfg.GRPCAddr, "err", err)
		os.Exit(1)
	}

	tlsOpt, err := grpcx.ServerTLSOption(grpcx.TLSOptions{
		Enabled:  cfg.GRPCTLS.Enabled,
		CertFile: cfg.GRPCTLS.CertFile,
		KeyFile:  cfg.GRPCTLS.KeyFile,
		CAFile:   cfg.GRPCTLS.CAFile,
	})
	if err != nil {
		logger.Error("failed to configure grpc mTLS", "err", err)
		os.Exit(1)
	}

	grpcSrv := grpcx.NewServerWithOptions(logger, []grpc.ServerOption{tlsOpt}, reg.UnaryServerInterceptor())
	authv1.RegisterAuthServiceServer(grpcSrv, auth.NewGRPCServer(svc))

	healthSrv := health.NewServer()
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthSrv.SetServingStatus(authv1.AuthService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(grpcSrv, healthSrv)

	if cfg.Env == "development" {
		reflection.Register(grpcSrv)
	}

	go func() {
		logger.Info("auth service listening", "addr", srv.Addr, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	go func() {
		logger.Info("auth grpc listening", "addr", cfg.GRPCAddr, "env", cfg.Env)
		if err := grpcSrv.Serve(grpcLis); err != nil {
			logger.Error("grpc server failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()

	logger.Info("shutting down gracefully")
	healthSrv.Shutdown()

	shutdownCtx, cancel := context.WithTimeout(
		context.Background(),
		cfg.ShutdownTimeout,
	)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("shutdown failed", "err", err)
		}
	}()
	go func() {
		defer wg.Done()
		grpcx.Shutdown(shutdownCtx, grpcSrv)
	}()
	wg.Wait()

	pool.Close()
	if err := tp.Shutdown(shutdownCtx); err != nil {
		logger.Warn("telemetry shutdown failed", "err", err)
	}
	logger.Info("server stopped")
}
