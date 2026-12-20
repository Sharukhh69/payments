package main

import (
	"context"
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

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/natsx"
	"github.com/sharukhh69/payment/internal/platform/outbox"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/platform/pprof"
	platformredis "github.com/sharukhh69/payment/internal/platform/redis"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
	"github.com/sharukhh69/payment/internal/wallet"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

var version = "dev"

func main() {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration:\n%v\n", err)
		os.Exit(1)
	}

	logger := logging.New(logging.Options{
		Service: "wallet",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})

	verifier, err := authn.LoadVerifier(cfg.JWTPublicKeyFile)
	if err != nil {
		logger.Error("failed to load jwt public key", "err", err, "path", cfg.JWTPublicKeyFile)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	tp, err := telemetry.Init(ctx, telemetry.Options{
		ServiceName:    "wallet",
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

	rdb, err := platformredis.NewClient(ctx, cfg.RedisURL, logger)
	if err != nil {
		logger.Warn("redis unavailable; running without idempotency cache", "err", err)
		rdb = nil
	}

	idemStore := idempotency.NewStore(pool, rdb)
	go idemStore.Cleanup(ctx, 15*time.Minute)

	nc, js, err := natsx.Connect(cfg.NATSURL, "wallet", logger)
	if err != nil {
		logger.Error("failed to connect to nats", "err", err)
		os.Exit(1)
	}
	if _, err := natsx.EnsureStream(ctx, js, walletevents.StreamConfig(cfg.NATSReplicas), logger); err != nil {
		logger.Error("failed to ensure wallet jetstream stream", "err", err)
		os.Exit(1)
	}

	reg := metrics.NewRegistry("wallet")

	relayCtx, cancelRelay := context.WithCancel(context.Background())
	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		outbox.NewRelay(pool, js, logger, outbox.WithMetrics(reg, "wallet")).Run(relayCtx)
	}()

	walletMetrics := wallet.NewMetrics(reg)
	store := wallet.NewStore(pool)
	svc := wallet.NewService(store)
	svc.SetMetrics(walletMetrics)

	// HTTP server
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
	wallet.NewHandler(svc, idemStore).RegisterRoutes(mux, verifier)
	mux.HandleFunc("/", httpx.NotFound)

	httpSrv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpx.Chain(
			mux,
			httpx.RequestID,
			httpx.Tracing("wallet"),
			reg.HTTPMiddleware(),
			httpx.AccessLog(logger),
			httpx.Recover(logger),
		),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// gRPC server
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

	grpcSrv := grpcx.NewServerWithOptions(
		logger,
		[]grpc.ServerOption{tlsOpt},
		reg.UnaryServerInterceptor(),
		authn.UnaryInterceptor(
			verifier,
			healthpb.Health_ServiceDesc.ServiceName,
			walletv1.HoldService_ServiceDesc.ServiceName,
		),
	)
	holdSrv := wallet.NewHoldGRPCServer(store)
	holdSrv.SetMetrics(walletMetrics)
	walletv1.RegisterWalletServiceServer(grpcSrv, wallet.NewGRPCServer(svc, idemStore))
	walletv1.RegisterHoldServiceServer(grpcSrv, holdSrv)

	healthSrv := health.NewServer()
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthSrv.SetServingStatus(walletv1.WalletService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	healthSrv.SetServingStatus(walletv1.HoldService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(grpcSrv, healthSrv)

	if cfg.Env == "development" {
		reflection.Register(grpcSrv)
	}

	go func() {
		logger.Info("wallet http listening", "addr", httpSrv.Addr, "env", cfg.Env)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "err", err)
			os.Exit(1)
		}
	}()

	go func() {
		logger.Info("wallet grpc listening", "addr", cfg.GRPCAddr, "env", cfg.Env)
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
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			logger.Error("http shutdown failed", "err", err)
		}
	}()
	go func() {
		defer wg.Done()
		grpcx.Shutdown(shutdownCtx, grpcSrv)
	}()
	wg.Wait()

	// Drain outbox relay after HTTP/gRPC handlers have stopped writing.
	cancelRelay()
	<-relayDone

	nc.Close()
	if rdb != nil {
		if err := rdb.Close(); err != nil {
			logger.Warn("redis close failed", "err", err)
		}
	}
	pool.Close()
	if err := tp.Shutdown(shutdownCtx); err != nil {
		logger.Warn("telemetry shutdown failed", "err", err)
	}
	logger.Info("server stopped")
}
