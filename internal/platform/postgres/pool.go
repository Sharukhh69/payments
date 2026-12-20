package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sharukhh69/payment/internal/platform/config"
)

// NewPool creates a configured pgxpool.Pool with default lifetime/idle settings
// and verifies connectivity with an immediate Ping.
func NewPool(ctx context.Context, dsn string, maxConns int32) (*pgxpool.Pool, error) {
	if maxConns <= 0 {
		maxConns = 10
	}
	return NewPoolWithConfig(ctx, dsn, config.DBPoolConfig{
		MinConns:              min(2, maxConns),
		MaxConns:              maxConns,
		MaxConnLifetime:       time.Hour,
		MaxConnLifetimeJitter: 5 * time.Minute,
		MaxConnIdleTime:       15 * time.Minute,
		HealthCheckPeriod:     30 * time.Second,
		ConnectTimeout:        5 * time.Second,
	})
}

// NewPoolWithConfig creates a pgxpool.Pool using explicit PoolConfig bounds.
// If Ping fails, the pool is closed before returning the error.
func NewPoolWithConfig(ctx context.Context, dsn string, poolCfg config.DBPoolConfig) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}

	if poolCfg.MaxConns <= 0 {
		poolCfg.MaxConns = 10
	}
	cfg.MinConns = poolCfg.MinConns
	cfg.MaxConns = poolCfg.MaxConns
	cfg.MaxConnLifetime = poolCfg.MaxConnLifetime
	cfg.MaxConnLifetimeJitter = poolCfg.MaxConnLifetimeJitter
	cfg.MaxConnIdleTime = poolCfg.MaxConnIdleTime
	cfg.HealthCheckPeriod = poolCfg.HealthCheckPeriod
	cfg.ConnConfig.ConnectTimeout = poolCfg.ConnectTimeout
	cfg.ConnConfig.Tracer = &queryTracer{}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create postgres pool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	return pool, nil
}
