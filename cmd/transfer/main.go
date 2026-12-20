package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/natsx"
	"github.com/sharukhh69/payment/internal/platform/outbox"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/platform/pprof"
	"github.com/sharukhh69/payment/internal/platform/redis"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
	"github.com/sharukhh69/payment/internal/risk"
	"github.com/sharukhh69/payment/internal/transfer"
	"github.com/sharukhh69/payment/internal/transfer/transferevents"
	"github.com/sharukhh69/payment/internal/wallet/walletclient"
)

var version = "dev"

func main() {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration:\n%v\n", err)
		os.Exit(1)
	}

	logger := logging.New(logging.Options{
		Service: "transfer",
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
		ServiceName:    "transfer",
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

	nc, js, err := natsx.Connect(cfg.NATSURL, "transfer", logger)
	if err != nil {
		logger.Error("failed to connect to nats", "err", err)
		os.Exit(1)
	}
	if _, err := natsx.EnsureStream(ctx, js, transferevents.StreamConfig(cfg.NATSReplicas), logger); err != nil {
		logger.Error("failed to ensure transfer jetstream stream", "err", err)
		os.Exit(1)
	}

	reg := metrics.NewRegistry("transfer")

	walletTLSOpt, err := grpcx.ClientTLSOption(grpcx.TLSOptions{
		Enabled:  cfg.GRPCTLS.Enabled,
		CertFile: cfg.GRPCTLS.CertFile,
		KeyFile:  cfg.GRPCTLS.KeyFile,
		CAFile:   cfg.GRPCTLS.CAFile,
	})
	if err != nil {
		logger.Error("failed to configure wallet grpc mTLS", "err", err)
		os.Exit(1)
	}

	walletClient, err := walletclient.New(
		cfg.WalletAddr,
		walletTLSOpt,
		grpc.WithChainUnaryInterceptor(reg.UnaryClientInterceptor()),
	)
	if err != nil {
		logger.Error("failed to create wallet gRPC client", "err", err, "addr", cfg.WalletAddr)
		os.Exit(1)
	}

	store := transfer.NewStore(pool)
	orch := transfer.NewOrchestrator(
		store,
		transfer.NewGRPCWalletClient(walletClient),
		logger,
		transfer.WithMetrics(transfer.NewMetrics(reg)),
	)

	orchCtx, cancelOrch := context.WithCancel(context.Background())
	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		orch.Run(orchCtx)
	}()

	relayCtx, cancelRelay := context.WithCancel(context.Background())
	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		outbox.NewRelay(pool, js, logger, outbox.WithMetrics(reg, "transfer")).Run(relayCtx)
	}()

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

	var velStore risk.VelocityStore = risk.NewMemoryVelocityStore()
	if cfg.RedisURL != "" {
		rdb, rErr := redis.NewClient(ctx, cfg.RedisURL, logger)
		if rErr != nil {
			logger.Warn("failed to connect to redis for risk velocity; falling back to in-memory store", "err", rErr)
		} else {
			defer func() { _ = rdb.Close() }()
			velStore = risk.NewRedisVelocityStore(rdb)
		}
	}
	riskEngine := risk.NewEngine(risk.DefaultConfig(), velStore, risk.WithMetrics(risk.NewMetrics(reg)))

	transferHandler := transfer.NewHandler(store, orch)
	transferHandler.SetRiskEvaluator(riskEngine)
	transferHandler.RegisterRoutes(mux, verifier)
	mux.HandleFunc("/", httpx.NotFound)

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpx.Chain(
			mux,
			httpx.RequestID,
			httpx.Tracing("transfer"),
			reg.HTTPMiddleware(),
			httpx.AccessLog(logger),
			httpx.Recover(logger),
		),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("transfer service listening", "addr", srv.Addr, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()

	logger.Info("shutting down gracefully")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("http shutdown failed", "err", err)
	}

	// Stop orchestrator first, then drain outbox relay, then close clients/pool.
	cancelOrch()
	<-orchDone

	cancelRelay()
	<-relayDone

	_ = walletClient.Close()
	nc.Close()
	pool.Close()
	if err := tp.Shutdown(shutdownCtx); err != nil {
		logger.Warn("telemetry shutdown failed", "err", err)
	}
	logger.Info("transfer service stopped")
}
