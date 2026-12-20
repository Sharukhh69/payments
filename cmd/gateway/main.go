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

	"github.com/sharukhh69/payment/internal/gateway"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/pprof"
	platformredis "github.com/sharukhh69/payment/internal/platform/redis"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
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
		Service: "gateway",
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
		ServiceName:    "gateway",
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

	rdb, err := platformredis.NewClient(ctx, cfg.RedisURL, logger)
	if err != nil {
		logger.Warn("redis unavailable; rate limiting will fail open", "err", err)
		rdb = nil
	}

	reg := metrics.NewRegistry("gateway")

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

	handler := gateway.New(gateway.Options{
		Logger:      logger,
		Verifier:    verifier,
		AuthURL:     cfg.AuthURL,
		TransferURL: cfg.TransferURL,
		Wallet:      walletClient,
		IPLimiter:   gateway.NewLimiter(rdb, "rl:ip", cfg.IPRateLimit, time.Minute),
		UserLimiter: gateway.NewLimiter(rdb, "rl:user", cfg.UserRateLimit, time.Minute),
		CORSOrigins: cfg.CORSOrigins,
		Metrics:     reg,
	})

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("gateway listening", "addr", srv.Addr, "env", cfg.Env, "auth_url", cfg.AuthURL.String(), "wallet_addr", cfg.WalletAddr)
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

	_ = walletClient.Close()
	if rdb != nil {
		_ = rdb.Close()
	}
	if err := tp.Shutdown(shutdownCtx); err != nil {
		logger.Warn("telemetry shutdown failed", "err", err)
	}
	logger.Info("gateway stopped")
}
