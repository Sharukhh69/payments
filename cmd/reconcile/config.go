package main

import (
	"log/slog"
	"os"
	"time"

	"github.com/sharukhh69/payment/internal/platform/config"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

type reconcileConfig struct {
	Env                 string
	HTTPAddr            string
	ShutdownTimeout     time.Duration
	LogLevel            slog.Level
	LogFormat           string
	DatabaseURL         string
	WalletDatabaseURL   string
	TransferDatabaseURL string
	DBMaxConns          int32
	Interval            time.Duration
	StuckSLA            time.Duration
	RunTimeout          time.Duration
	Pprof               config.PprofConfig
	Telemetry           config.TelemetryConfig
}

func loadConfig() (reconcileConfig, error) {
	env := config.New(os.LookupEnv)

	appEnv := env.OneOf("RECONCILE_ENV", "development", "development", "production")
	defaultLogFormat := "text"
	if appEnv == "production" {
		defaultLogFormat = "json"
	}

	maxConns := env.Int("RECONCILE_DB_MAX_CONNS", 10)
	if maxConns < 1 || maxConns > 100 {
		env.Invalid("RECONCILE_DB_MAX_CONNS", "must be between 1 and 100")
	}

	shutdownTimeout := env.Duration("RECONCILE_SHUTDOWN_TIMEOUT", 10*time.Second)
	if shutdownTimeout <= 0 {
		env.Invalid("RECONCILE_SHUTDOWN_TIMEOUT", "must be positive")
	}

	interval := env.Duration("RECONCILE_INTERVAL", 24*time.Hour)
	if interval <= 0 {
		env.Invalid("RECONCILE_INTERVAL", "must be positive")
	}

	stuckSLA := env.Duration("RECONCILE_STUCK_SLA", 15*time.Minute)
	if stuckSLA <= 0 {
		env.Invalid("RECONCILE_STUCK_SLA", "must be positive")
	}

	runTimeout := env.Duration("RECONCILE_RUN_TIMEOUT", 5*time.Minute)
	if runTimeout <= 0 {
		env.Invalid("RECONCILE_RUN_TIMEOUT", "must be positive")
	}

	cfg := reconcileConfig{
		Env:                 appEnv,
		HTTPAddr:            env.String("RECONCILE_HTTP_ADDR", ":8085"),
		ShutdownTimeout:     shutdownTimeout,
		LogLevel:            config.Parse(env, "RECONCILE_LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		LogFormat:           env.OneOf("RECONCILE_LOG_FORMAT", defaultLogFormat, "text", "json"),
		DatabaseURL:         env.Required("RECONCILE_DATABASE_URL"),
		WalletDatabaseURL:   env.Required("RECONCILE_WALLET_DATABASE_URL"),
		TransferDatabaseURL: env.Required("RECONCILE_TRANSFER_DATABASE_URL"),
		DBMaxConns:          int32(maxConns),
		Interval:            interval,
		StuckSLA:            stuckSLA,
		RunTimeout:          runTimeout,
		Pprof:               env.Pprof(),
		Telemetry:           env.Telemetry(),
	}

	if err := env.Err(); err != nil {
		return reconcileConfig{}, err
	}
	return cfg, nil
}
