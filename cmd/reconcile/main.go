package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/platform/pprof"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
	"github.com/sharukhh69/payment/internal/reconciliation"
)

var version = "dev"

func main() {
	once := flag.Bool("once", false, "run a single reconciliation pass and exit")
	fromFlag := flag.String("from", "", "window start (RFC3339 or YYYY-MM-DD, defaults to previous UTC day)")
	toFlag := flag.String("to", "", "window end (RFC3339 or YYYY-MM-DD, defaults to previous UTC day)")
	flag.Parse()

	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration:\n%v\n", err)
		os.Exit(1)
	}

	logger := logging.New(logging.Options{
		Service: "reconcile",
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
		ServiceName:    "reconcile",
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
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		_ = tp.Shutdown(shutCtx)
	}()

	pprofSrv := pprof.Start(cfg.Pprof.Enabled, cfg.Pprof.Addr, logger)
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		_ = pprofSrv.Shutdown(shutCtx)
	}()

	reconPool, err := postgres.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		logger.Error("failed to connect to reconciliation postgres", "err", err)
		os.Exit(1)
	}
	defer reconPool.Close()

	walletPool, err := postgres.NewPool(ctx, cfg.WalletDatabaseURL, cfg.DBMaxConns)
	if err != nil {
		logger.Error("failed to connect to wallet postgres", "err", err)
		os.Exit(1)
	}
	defer walletPool.Close()

	transferPool, err := postgres.NewPool(ctx, cfg.TransferDatabaseURL, cfg.DBMaxConns)
	if err != nil {
		logger.Error("failed to connect to transfer postgres", "err", err)
		os.Exit(1)
	}
	defer transferPool.Close()

	reg := metrics.NewRegistry("reconcile")
	reconMetrics := reconciliation.NewMetrics(reg)

	runner := reconciliation.NewRunner(
		reconPool,
		walletPool,
		transferPool,
		logger,
		reconMetrics,
		reconciliation.Options{
			StuckSLA:   cfg.StuckSLA,
			RunTimeout: cfg.RunTimeout,
		},
	)

	if *once {
		start, end := reconciliation.DefaultWindow(time.Now())
		if *fromFlag != "" {
			start, err = reconciliation.ParseTimestamp(*fromFlag)
			if err != nil {
				logger.Error("invalid -from timestamp", "value", *fromFlag, "err", err)
				os.Exit(1)
			}
		}
		if *toFlag != "" {
			end, err = reconciliation.ParseTimestamp(*toFlag)
			if err != nil {
				logger.Error("invalid -to timestamp", "value", *toFlag, "err", err)
				os.Exit(1)
			}
		}

		report, err := runner.Run(ctx, start, end)
		if err != nil {
			logger.Error("one-shot reconciliation failed", "err", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)

		if report.DiscrepancyCount > 0 {
			os.Exit(2)
		}
		return
	}

	schedCtx, cancelSched := context.WithCancel(context.Background())
	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		runner.RunScheduled(schedCtx, cfg.Interval)
	}()

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", reg.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_ = httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		for name, p := range map[string]interface{ Ping(context.Context) error }{
			"reconciliation": reconPool,
			"wallet":         walletPool,
			"transfer":       transferPool,
		} {
			if err := p.Ping(pingCtx); err != nil {
				logger.WarnContext(r.Context(), "readiness check failed", "db", name, "err", err)
				_ = httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "db": name})
				return
			}
		}
		_ = httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	reconciliation.NewHandler(runner).RegisterRoutes(mux)
	mux.HandleFunc("/", httpx.NotFound)

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpx.Chain(
			mux,
			httpx.RequestID,
			httpx.Tracing("reconcile"),
			reg.HTTPMiddleware(),
			httpx.AccessLog(logger),
			httpx.Recover(logger),
		),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("reconcile service starting", "addr", cfg.HTTPAddr, "interval", cfg.Interval)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		logger.Error("server failed", "err", err)
		cancelSched()
		<-schedDone
		os.Exit(1)
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutCtx); err != nil {
		logger.Error("http server shutdown error", "err", err)
	}
	cancelSched()
	<-schedDone
	logger.Info("reconcile service stopped")
}
