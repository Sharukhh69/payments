package notification

import (
	"log/slog"
	"time"

	"github.com/sharukhh69/payment/internal/platform/config"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

// Config holds typed runtime configuration for the notification service.
type Config struct {
	Env             string
	HTTPAddr        string
	ShutdownTimeout time.Duration
	LogLevel        slog.Level
	LogFormat       string
	DatabaseURL     string
	DBMaxConns      int32
	NATSURL         string
	NATSReplicas    int
	AuthAddr        string
	WalletAddr      string
	SMTPHost        string
	SMTPPort        int
	SMTPFrom        string
	SMTPTimeout     time.Duration
	MaxRetries      int
	RetryBaseDelay  time.Duration
	RetryMaxDelay   time.Duration
	GRPCTLS         config.GRPCTLSConfig
	Pprof           config.PprofConfig
	Telemetry       config.TelemetryConfig
}

// LoadConfig loads and validates notification service configuration from lookup.
func LoadConfig(lookup func(string) (string, bool)) (Config, error) {
	env := config.New(lookup)

	appEnv := env.OneOf("NOTIFICATION_ENV", "development", "development", "production")
	defaultLogFormat := "text"
	if appEnv == "production" {
		defaultLogFormat = "json"
	}

	maxConns := env.Int("NOTIFICATION_DB_MAX_CONNS", 10)
	if maxConns < 1 || maxConns > 100 {
		env.Invalid("NOTIFICATION_DB_MAX_CONNS", "must be between 1 and 100")
	}

	shutdownTimeout := env.Duration("NOTIFICATION_SHUTDOWN_TIMEOUT", 10*time.Second)
	if shutdownTimeout <= 0 {
		env.Invalid("NOTIFICATION_SHUTDOWN_TIMEOUT", "must be positive")
	}

	natsReplicas := env.Int("NOTIFICATION_NATS_REPLICAS", 1)
	if natsReplicas < 1 {
		env.Invalid("NOTIFICATION_NATS_REPLICAS", "must be >= 1")
	}

	smtpPort := env.Int("NOTIFICATION_SMTP_PORT", 1025)
	if smtpPort < 1 || smtpPort > 65535 {
		env.Invalid("NOTIFICATION_SMTP_PORT", "must be between 1 and 65535")
	}

	smtpTimeout := env.Duration("NOTIFICATION_SMTP_TIMEOUT", 5*time.Second)
	if smtpTimeout <= 0 {
		env.Invalid("NOTIFICATION_SMTP_TIMEOUT", "must be positive")
	}

	maxRetries := env.Int("NOTIFICATION_MAX_RETRIES", 5)
	if maxRetries < 1 || maxRetries > 100 {
		env.Invalid("NOTIFICATION_MAX_RETRIES", "must be between 1 and 100")
	}

	retryBase := env.Duration("NOTIFICATION_RETRY_BASE_DELAY", 1*time.Second)
	if retryBase <= 0 {
		env.Invalid("NOTIFICATION_RETRY_BASE_DELAY", "must be positive")
	}

	retryMax := env.Duration("NOTIFICATION_RETRY_MAX_DELAY", 30*time.Second)
	if retryMax < retryBase {
		env.Invalid("NOTIFICATION_RETRY_MAX_DELAY", "must be >= NOTIFICATION_RETRY_BASE_DELAY")
	}

	cfg := Config{
		Env:             appEnv,
		HTTPAddr:        env.String("NOTIFICATION_HTTP_ADDR", ":8084"),
		ShutdownTimeout: shutdownTimeout,
		LogLevel:        config.Parse(env, "NOTIFICATION_LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		LogFormat:       env.OneOf("NOTIFICATION_LOG_FORMAT", defaultLogFormat, "text", "json"),
		DatabaseURL:     env.Required("NOTIFICATION_DATABASE_URL"),
		DBMaxConns:      int32(maxConns),
		NATSURL:         env.String("NOTIFICATION_NATS_URL", "nats://localhost:4222"),
		NATSReplicas:    natsReplicas,
		AuthAddr:        env.String("NOTIFICATION_AUTH_ADDR", "localhost:9082"),
		WalletAddr:      env.String("NOTIFICATION_WALLET_ADDR", "localhost:9081"),
		SMTPHost:        env.String("NOTIFICATION_SMTP_HOST", "localhost"),
		SMTPPort:        smtpPort,
		SMTPFrom:        env.String("NOTIFICATION_SMTP_FROM", "no-reply@payments.local"),
		SMTPTimeout:     smtpTimeout,
		MaxRetries:      maxRetries,
		RetryBaseDelay:  retryBase,
		RetryMaxDelay:   retryMax,
		GRPCTLS:         env.GRPCTLS(),
		Pprof:           env.Pprof(),
		Telemetry:       env.Telemetry(),
	}

	if err := env.Err(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
