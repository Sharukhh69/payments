package config

import (
	"fmt"
	"net"
	"time"
)

// PprofConfig holds opt-in profiling server settings. Disabled by default.
type PprofConfig struct {
	Enabled bool
	Addr    string
}

// Pprof loads PPROF_ENABLED (default false) and PPROF_ADDR (default 127.0.0.1:6060).
func (e *Env) Pprof() PprofConfig {
	enabled := e.Bool("PPROF_ENABLED", false)
	addr := e.String("PPROF_ADDR", "127.0.0.1:6060")
	if enabled {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			e.Invalid("PPROF_ADDR", fmt.Sprintf("must be host:port, got %q", addr))
		}
	}
	return PprofConfig{
		Enabled: enabled,
		Addr:    addr,
	}
}

// DBPoolConfig holds tunable pgxpool parameters.
type DBPoolConfig struct {
	MinConns              int32
	MaxConns              int32
	MaxConnLifetime       time.Duration
	MaxConnLifetimeJitter time.Duration
	MaxConnIdleTime       time.Duration
	HealthCheckPeriod     time.Duration
	ConnectTimeout        time.Duration
}

// DBPool loads tunable Postgres pool settings with sensible production defaults.
func (e *Env) DBPool(prefix string, defaultMaxConns int) DBPoolConfig {
	maxConns := e.Int(prefix+"_DB_MAX_CONNS", defaultMaxConns)
	if maxConns < 1 || maxConns > 200 {
		e.Invalid(prefix+"_DB_MAX_CONNS", "must be between 1 and 200")
	}

	minConns := e.Int(prefix+"_DB_MIN_CONNS", min(2, maxConns))
	if minConns < 0 || minConns > maxConns {
		e.Invalid(prefix+"_DB_MIN_CONNS", "must be between 0 and DB_MAX_CONNS")
	}

	maxLifetime := e.Duration(prefix+"_DB_MAX_CONN_LIFETIME", time.Hour)
	if maxLifetime <= 0 {
		e.Invalid(prefix+"_DB_MAX_CONN_LIFETIME", "must be positive")
	}

	maxIdle := e.Duration(prefix+"_DB_MAX_CONN_IDLE_TIME", 15*time.Minute)
	if maxIdle <= 0 {
		e.Invalid(prefix+"_DB_MAX_CONN_IDLE_TIME", "must be positive")
	}

	healthPeriod := e.Duration(prefix+"_DB_HEALTH_CHECK_PERIOD", 30*time.Second)
	if healthPeriod <= 0 {
		e.Invalid(prefix+"_DB_HEALTH_CHECK_PERIOD", "must be positive")
	}

	return DBPoolConfig{
		MinConns:              int32(minConns),
		MaxConns:              int32(maxConns),
		MaxConnLifetime:       maxLifetime,
		MaxConnLifetimeJitter: 5 * time.Minute,
		MaxConnIdleTime:       maxIdle,
		HealthCheckPeriod:     healthPeriod,
		ConnectTimeout:        5 * time.Second,
	}
}
