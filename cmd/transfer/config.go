package main

import (
	"log/slog"
	"os"
	"time"

	"github.com/sharukhh69/payment/internal/platform/config"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

type transferConfig struct {
	Env              string
	HTTPAddr         string
	ShutdownTimeout  time.Duration
	LogLevel         slog.Level
	LogFormat        string
	DatabaseURL      string
	DBMaxConns       int32
	WalletAddr       string
	NATSURL          string
	NATSReplicas     int
	RedisURL         string
	JWTPublicKeyFile string
	GRPCTLS          config.GRPCTLSConfig
	Pprof            config.PprofConfig
	Telemetry        config.TelemetryConfig
}

func loadConfig() (transferConfig, error) {
	env := config.New(os.LookupEnv)

	appEnv := env.OneOf("TRANSFER_ENV", "development", "development", "production")
	defaultLogFormat := "text"
	if appEnv == "production" {
		defaultLogFormat = "json"
	}

	maxConns := env.Int("TRANSFER_DB_MAX_CONNS", 10)
	if maxConns < 1 || maxConns > 100 {
		env.Invalid("TRANSFER_DB_MAX_CONNS", "must be between 1 and 100")
	}

	shutdownTimeout := env.Duration("TRANSFER_SHUTDOWN_TIMEOUT", 10*time.Second)
	if shutdownTimeout <= 0 {
		env.Invalid("TRANSFER_SHUTDOWN_TIMEOUT", "must be positive")
	}

	natsReplicas := env.Int("TRANSFER_NATS_REPLICAS", 1)
	if natsReplicas < 1 {
		env.Invalid("TRANSFER_NATS_REPLICAS", "must be >= 1")
	}

	cfg := transferConfig{
		Env:              appEnv,
		HTTPAddr:         env.String("TRANSFER_HTTP_ADDR", ":8083"),
		ShutdownTimeout:  shutdownTimeout,
		LogLevel:         config.Parse(env, "TRANSFER_LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		LogFormat:        env.OneOf("TRANSFER_LOG_FORMAT", defaultLogFormat, "text", "json"),
		DatabaseURL:      env.Required("TRANSFER_DATABASE_URL"),
		DBMaxConns:       int32(maxConns),
		WalletAddr:       env.String("TRANSFER_WALLET_ADDR", "localhost:9081"),
		NATSURL:          env.String("TRANSFER_NATS_URL", "nats://localhost:4222"),
		NATSReplicas:     natsReplicas,
		RedisURL:         env.String("TRANSFER_REDIS_URL", ""),
		JWTPublicKeyFile: env.Required("TRANSFER_JWT_PUBLIC_KEY_FILE"),
		GRPCTLS:          env.GRPCTLS(),
		Pprof:            env.Pprof(),
		Telemetry:        env.Telemetry(),
	}

	if err := env.Err(); err != nil {
		return transferConfig{}, err
	}
	return cfg, nil
}
