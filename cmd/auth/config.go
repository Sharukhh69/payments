package main

import (
	"log/slog"
	"os"
	"time"

	"github.com/sharukhh69/payment/internal/platform/config"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

type authConfig struct {
	Env               string
	HTTPAddr          string
	GRPCAddr          string
	ShutdownTimeout   time.Duration
	LogLevel          slog.Level
	LogFormat         string
	DatabaseURL       string
	DBMaxConns        int32
	JWTPrivateKeyFile string
	AccessTokenTTL    time.Duration
	RefreshTokenTTL   time.Duration
	GRPCTLS           config.GRPCTLSConfig
	Pprof             config.PprofConfig
	Telemetry         config.TelemetryConfig
}

func loadConfig() (authConfig, error) {
	env := config.New(os.LookupEnv)

	appEnv := env.OneOf("AUTH_ENV", "development", "development", "production")
	defaultLogFormat := "text"
	if appEnv == "production" {
		defaultLogFormat = "json"
	}

	maxConns := env.Int("AUTH_DB_MAX_CONNS", 10)
	if maxConns < 1 || maxConns > 100 {
		env.Invalid("AUTH_DB_MAX_CONNS", "must be between 1 and 100")
	}

	shutdownTimeout := env.Duration("AUTH_SHUTDOWN_TIMEOUT", 10*time.Second)
	if shutdownTimeout <= 0 {
		env.Invalid("AUTH_SHUTDOWN_TIMEOUT", "must be positive")
	}

	accessTTL := env.Duration("AUTH_ACCESS_TOKEN_TTL", 15*time.Minute)
	if accessTTL <= 0 {
		env.Invalid("AUTH_ACCESS_TOKEN_TTL", "must be positive")
	}

	refreshTTL := env.Duration("AUTH_REFRESH_TOKEN_TTL", 720*time.Hour)
	if refreshTTL <= 0 {
		env.Invalid("AUTH_REFRESH_TOKEN_TTL", "must be positive")
	}

	cfg := authConfig{
		Env:               appEnv,
		HTTPAddr:          env.String("AUTH_HTTP_ADDR", ":8082"),
		GRPCAddr:          env.String("AUTH_GRPC_ADDR", ":9082"),
		ShutdownTimeout:   shutdownTimeout,
		LogLevel:          config.Parse(env, "AUTH_LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		LogFormat:         env.OneOf("AUTH_LOG_FORMAT", defaultLogFormat, "text", "json"),
		DatabaseURL:       env.Required("AUTH_DATABASE_URL"),
		DBMaxConns:        int32(maxConns),
		JWTPrivateKeyFile: env.String("AUTH_JWT_PRIVATE_KEY_FILE", "secrets/jwt_private.pem"),
		AccessTokenTTL:    accessTTL,
		RefreshTokenTTL:   refreshTTL,
		GRPCTLS:           env.GRPCTLS(),
		Pprof:             env.Pprof(),
		Telemetry:         env.Telemetry(),
	}

	if err := env.Err(); err != nil {
		return authConfig{}, err
	}
	return cfg, nil
}
