package main

import (
	"log/slog"
	"os"
	"time"

	"github.com/sharukhh69/payment/internal/platform/config"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

type walletConfig struct {
	Env              string
	HTTPAddr         string
	GRPCAddr         string
	ShutdownTimeout  time.Duration
	LogLevel         slog.Level
	LogFormat        string
	DatabaseURL      string
	DBMaxConns       int32
	RedisURL         string
	NATSURL          string
	NATSReplicas     int
	JWTPublicKeyFile string
	GRPCTLS          config.GRPCTLSConfig
	Pprof            config.PprofConfig
	Telemetry        config.TelemetryConfig
}

func loadConfig() (walletConfig, error) {
	env := config.New(os.LookupEnv)

	appEnv := env.OneOf("WALLET_ENV", "development", "development", "production")
	defaultLogFormat := "text"
	if appEnv == "production" {
		defaultLogFormat = "json"
	}

	maxConns := env.Int("WALLET_DB_MAX_CONNS", 10)
	if maxConns < 1 || maxConns > 100 {
		env.Invalid("WALLET_DB_MAX_CONNS", "must be between 1 and 100")
	}

	shutdownTimeout := env.Duration("WALLET_SHUTDOWN_TIMEOUT", 10*time.Second)
	if shutdownTimeout <= 0 {
		env.Invalid("WALLET_SHUTDOWN_TIMEOUT", "must be positive")
	}

	natsReplicas := env.Int("WALLET_NATS_REPLICAS", 1)
	if natsReplicas < 1 {
		env.Invalid("WALLET_NATS_REPLICAS", "must be >= 1")
	}

	cfg := walletConfig{
		Env:              appEnv,
		HTTPAddr:         env.String("WALLET_HTTP_ADDR", ":8081"),
		GRPCAddr:         env.String("WALLET_GRPC_ADDR", ":9081"),
		ShutdownTimeout:  shutdownTimeout,
		LogLevel:         config.Parse(env, "WALLET_LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		LogFormat:        env.OneOf("WALLET_LOG_FORMAT", defaultLogFormat, "text", "json"),
		DatabaseURL:      env.Required("WALLET_DATABASE_URL"),
		DBMaxConns:       int32(maxConns),
		RedisURL:         env.String("WALLET_REDIS_URL", "redis://localhost:6379/0"),
		NATSURL:          env.String("WALLET_NATS_URL", "nats://localhost:4222"),
		NATSReplicas:     natsReplicas,
		JWTPublicKeyFile: env.Required("WALLET_JWT_PUBLIC_KEY_FILE"),
		GRPCTLS:          env.GRPCTLS(),
		Pprof:            env.Pprof(),
		Telemetry:        env.Telemetry(),
	}

	if err := env.Err(); err != nil {
		return walletConfig{}, err
	}
	return cfg, nil
}
