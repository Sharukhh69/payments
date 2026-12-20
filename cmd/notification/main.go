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

	"github.com/sharukhh69/payment/internal/auth/authclient"
	"github.com/sharukhh69/payment/internal/notification"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/natsx"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/platform/pprof"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
	"github.com/sharukhh69/payment/internal/transfer/transferevents"
	"github.com/sharukhh69/payment/internal/wallet/walletclient"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
	"github.com/sharukhh69/payment/internal/webhook"
)

var version = "dev"

func main() {
	cfg, err := notification.LoadConfig(os.LookupEnv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration:\n%v\n", err)
		os.Exit(1)
	}

	logger := logging.New(logging.Options{
		Service: "notification",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})

	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	tp, err := telemetry.Init(ctx, telemetry.Options{
		ServiceName:    "notification",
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

	nc, js, err := natsx.Connect(cfg.NATSURL, "notification", logger)
	if err != nil {
		logger.Error("failed to connect to nats", "err", err)
		os.Exit(1)
	}

	transferStream, err := natsx.EnsureStream(ctx, js, transferevents.StreamConfig(cfg.NATSReplicas), logger)
	if err != nil {
		logger.Error("failed to ensure transfer stream", "err", err)
		os.Exit(1)
	}
	walletStream, err := natsx.EnsureStream(ctx, js, walletevents.StreamConfig(cfg.NATSReplicas), logger)
	if err != nil {
		logger.Error("failed to ensure wallet stream", "err", err)
		os.Exit(1)
	}
	if _, err := natsx.EnsureStream(ctx, js, notification.DLQStreamConfig(cfg.NATSReplicas), logger); err != nil {
		logger.Error("failed to ensure notification dlq stream", "err", err)
		os.Exit(1)
	}

	reg := metrics.NewRegistry("notification")

	clientTLSOpt, err := grpcx.ClientTLSOption(grpcx.TLSOptions{
		Enabled:  cfg.GRPCTLS.Enabled,
		CertFile: cfg.GRPCTLS.CertFile,
		KeyFile:  cfg.GRPCTLS.KeyFile,
		CAFile:   cfg.GRPCTLS.CAFile,
	})
	if err != nil {
		logger.Error("failed to configure grpc mTLS", "err", err)
		os.Exit(1)
	}

	authClient, err := authclient.New(
		cfg.AuthAddr,
		clientTLSOpt,
		grpc.WithChainUnaryInterceptor(reg.UnaryClientInterceptor()),
	)
	if err != nil {
		logger.Error("failed to create auth gRPC client", "err", err, "addr", cfg.AuthAddr)
		os.Exit(1)
	}

	walletClient, err := walletclient.New(
		cfg.WalletAddr,
		clientTLSOpt,
		grpc.WithChainUnaryInterceptor(reg.UnaryClientInterceptor()),
	)
	if err != nil {
		logger.Error("failed to create wallet gRPC client", "err", err, "addr", cfg.WalletAddr)
		os.Exit(1)
	}

	notifMetrics := notification.NewMetrics(reg)
	store := notification.NewPostgresStore(pool)
	sender := notification.NewSMTPSender(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPFrom, cfg.SMTPTimeout)
	svc := notification.NewService(
		store,
		notification.NewGRPCUserLookup(authClient),
		notification.NewGRPCWalletOwnerLookup(walletClient.Hold),
		sender,
		logger,
	)
	svc.SetMetrics(notifMetrics)

	consumer := notification.NewConsumer(
		svc,
		store,
		js,
		logger,
		cfg.MaxRetries,
		cfg.RetryBaseDelay,
		cfg.RetryMaxDelay,
	)
	consumer.SetMetrics(notifMetrics)

	webhookStore := webhook.NewPostgresStore(pool)
	webhookDispatcher := webhook.NewDispatcher(
		webhookStore,
		logger,
		webhook.WithMetrics(webhook.NewMetrics(reg)),
	)
	consumer.SetEventHook(func(hookCtx context.Context, subject string, data []byte) {
		if err := webhookDispatcher.DispatchEvent(hookCtx, data); err != nil {
			logger.WarnContext(hookCtx, "webhook dispatch failed", "subject", subject, "err", err)
		}
	})

	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := webhookDispatcher.ProcessDue(ctx, 50); err != nil && ctx.Err() == nil {
					logger.WarnContext(ctx, "webhook retry poll failed", "err", err)
				}
			}
		}
	}()

	ccTransfer, err := consumer.StartStreamConsumer(ctx, transferStream, "notification-transfer")
	if err != nil {
		logger.Error("failed to start transfer consumer", "err", err)
		os.Exit(1)
	}
	ccWallet, err := consumer.StartStreamConsumer(ctx, walletStream, "notification-wallet")
	if err != nil {
		logger.Error("failed to start wallet consumer", "err", err)
		os.Exit(1)
	}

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
	notification.NewHandler(svc).RegisterRoutes(mux)
	webhook.NewHandler(webhookStore).RegisterInternalRoutes(mux)
	mux.HandleFunc("/", httpx.NotFound)

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpx.Chain(
			mux,
			httpx.RequestID,
			httpx.Tracing("notification"),
			reg.HTTPMiddleware(),
			httpx.AccessLog(logger),
			httpx.Recover(logger),
		),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("notification service listening", "addr", srv.Addr, "env", cfg.Env)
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

	ccTransfer.Stop()
	ccWallet.Stop()
	_ = authClient.Close()
	_ = walletClient.Close()
	nc.Close()
	pool.Close()
	if err := tp.Shutdown(shutdownCtx); err != nil {
		logger.Warn("telemetry shutdown failed", "err", err)
	}
	logger.Info("notification service stopped")
}
