package redis

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

type slogAdapter struct {
	logger *slog.Logger
}

func (a *slogAdapter) Printf(ctx context.Context, format string, v ...interface{}) {
	if a.logger != nil {
		a.logger.DebugContext(ctx, fmt.Sprintf(format, v...))
	}
}

// NewClient creates a fast-fail Redis client configured for cache use.
// Internal go-redis logs are routed to logger at DEBUG level.
func NewClient(ctx context.Context, redisURL string, logger *slog.Logger) (*redis.Client, error) {
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}

	opts.DialTimeout = 500 * time.Millisecond
	opts.ReadTimeout = 200 * time.Millisecond
	opts.WriteTimeout = 200 * time.Millisecond
	opts.PoolTimeout = 300 * time.Millisecond
	opts.PoolSize = 32
	opts.MinIdleConns = 4
	opts.ConnMaxIdleTime = 5 * time.Minute
	opts.MaxRetries = 0

	if logger != nil {
		redis.SetLogger(&slogAdapter{logger: logger})
	}

	client := redis.NewClient(opts)

	pingCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}

	return client, nil
}
