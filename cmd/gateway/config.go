package main

import (
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sharukhh69/payment/internal/platform/config"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

type gatewayConfig struct {
	Env              string
	HTTPAddr         string
	ShutdownTimeout  time.Duration
	LogLevel         slog.Level
	LogFormat        string
	AuthURL          *url.URL
	TransferURL      *url.URL
	WalletAddr       string
	RedisURL         string
	JWTPublicKeyFile string
	IPRateLimit      int
	UserRateLimit    int
	CORSOrigins      []string
	GRPCTLS          config.GRPCTLSConfig
	Pprof            config.PprofConfig
	Telemetry        config.TelemetryConfig
}

func loadConfig() (gatewayConfig, error) {
	env := config.New(os.LookupEnv)

	appEnv := env.OneOf("GATEWAY_ENV", "development", "development", "production")
	defaultLogFormat := "text"
	if appEnv == "production" {
		defaultLogFormat = "json"
	}

	shutdownTimeout := env.Duration("GATEWAY_SHUTDOWN_TIMEOUT", 10*time.Second)
	if shutdownTimeout <= 0 {
		env.Invalid("GATEWAY_SHUTDOWN_TIMEOUT", "must be positive")
	}

	defaultAuthURL, _ := url.Parse("http://localhost:8082")
	authURL := config.Parse(env, "GATEWAY_AUTH_URL", defaultAuthURL, func(s string) (*url.URL, error) {
		u, err := url.Parse(s)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, os.ErrInvalid
		}
		return u, nil
	})

	defaultTransferURL, _ := url.Parse("http://localhost:8083")
	transferURL := config.Parse(env, "GATEWAY_TRANSFER_URL", defaultTransferURL, func(s string) (*url.URL, error) {
		u, err := url.Parse(s)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, os.ErrInvalid
		}
		return u, nil
	})

	ipLimit := env.Int("GATEWAY_IP_RATE_LIMIT", 20)
	if ipLimit < 1 {
		env.Invalid("GATEWAY_IP_RATE_LIMIT", "must be >= 1")
	}

	userLimit := env.Int("GATEWAY_USER_RATE_LIMIT", 120)
	if userLimit < 1 {
		env.Invalid("GATEWAY_USER_RATE_LIMIT", "must be >= 1")
	}

	var corsOrigins []string
	if raw := env.String("GATEWAY_CORS_ORIGINS", ""); raw != "" {
		for _, o := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(o); trimmed != "" {
				corsOrigins = append(corsOrigins, trimmed)
			}
		}
	}

	cfg := gatewayConfig{
		Env:              appEnv,
		HTTPAddr:         env.String("GATEWAY_HTTP_ADDR", ":8080"),
		ShutdownTimeout:  shutdownTimeout,
		LogLevel:         config.Parse(env, "GATEWAY_LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		LogFormat:        env.OneOf("GATEWAY_LOG_FORMAT", defaultLogFormat, "text", "json"),
		AuthURL:          authURL,
		TransferURL:      transferURL,
		WalletAddr:       env.String("GATEWAY_WALLET_ADDR", "localhost:9081"),
		RedisURL:         env.String("GATEWAY_REDIS_URL", "redis://localhost:6379/0"),
		JWTPublicKeyFile: env.Required("GATEWAY_JWT_PUBLIC_KEY_FILE"),
		IPRateLimit:      ipLimit,
		UserRateLimit:    userLimit,
		CORSOrigins:      corsOrigins,
		GRPCTLS:          env.GRPCTLS(),
		Pprof:            env.Pprof(),
		Telemetry:        env.Telemetry(),
	}

	if err := env.Err(); err != nil {
		return gatewayConfig{}, err
	}
	return cfg, nil
}
