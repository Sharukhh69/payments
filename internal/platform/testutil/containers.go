package testutil

import (
	"context"
	"fmt"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	pgpool "github.com/sharukhh69/payment/internal/platform/postgres"
)

const (
	postgresImage = "postgres:17-alpine"
	natsImage     = "nats:2.11-alpine"
	redisImage    = "redis:8-alpine"
)

// RequireDocker skips the test when -short is set or when no healthy Docker
// daemon is available.
func RequireDocker(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test in -short mode")
	}
	testcontainers.SkipIfProviderIsNotHealthy(t)
}

// StartPostgres starts an ephemeral PostgreSQL container, applies all
// migrations for service, and returns a ready pgxpool.Pool and DSN.
func StartPostgres(t *testing.T, service string) (*pgxpool.Pool, string) {
	t.Helper()
	RequireDocker(t)

	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase(service),
		tcpostgres.WithUsername("payments"),
		tcpostgres.WithPassword("payments"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		_ = testcontainers.TerminateContainer(ctr)
	})

	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("postgres connection string: %v", err)
	}

	if err := ApplyMigrations(ctx, dsn, service); err != nil {
		t.Fatalf("apply migrations for %s: %v", service, err)
	}

	pool, err := pgpool.NewPool(ctx, dsn, 16)
	if err != nil {
		t.Fatalf("new postgres pool: %v", err)
	}
	t.Cleanup(pool.Close)

	return pool, dsn
}

// StartPostgresMultiDB starts a single ephemeral PostgreSQL container, creates a
// dedicated database per service, applies each service's migrations, and returns
// pools and DSNs keyed by service name.
func StartPostgresMultiDB(t *testing.T, services ...string) (map[string]*pgxpool.Pool, map[string]string) {
	t.Helper()
	RequireDocker(t)

	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase("postgres"),
		tcpostgres.WithUsername("payments"),
		tcpostgres.WithPassword("payments"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		_ = testcontainers.TerminateContainer(ctr)
	})

	adminDSN, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("postgres admin connection string: %v", err)
	}

	adminConn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}
	defer func() { _ = adminConn.Close(ctx) }()

	pools := make(map[string]*pgxpool.Pool, len(services))
	dsns := make(map[string]string, len(services))

	for _, svc := range services {
		if _, err := adminConn.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s", pgx.Identifier{svc}.Sanitize())); err != nil {
			t.Fatalf("create database %s: %v", svc, err)
		}

		svcDSN, err := replaceDBName(adminDSN, svc)
		if err != nil {
			t.Fatalf("build dsn for %s: %v", svc, err)
		}

		if err := ApplyMigrations(ctx, svcDSN, svc); err != nil {
			t.Fatalf("apply migrations for %s: %v", svc, err)
		}

		pool, err := pgpool.NewPool(ctx, svcDSN, 16)
		if err != nil {
			t.Fatalf("new pool for %s: %v", svc, err)
		}
		t.Cleanup(pool.Close)

		pools[svc] = pool
		dsns[svc] = svcDSN
	}

	return pools, dsns
}

func replaceDBName(dsn, dbName string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	u.Path = "/" + dbName
	return u.String(), nil
}

// StartNATS starts an ephemeral NATS JetStream container and returns the
// container handle and its client connection URL.
func StartNATS(t *testing.T) (*tcnats.NATSContainer, string) {
	t.Helper()
	RequireDocker(t)

	ctx := context.Background()
	ctr, err := tcnats.Run(ctx, natsImage)
	if err != nil {
		t.Fatalf("start nats container: %v", err)
	}
	t.Cleanup(func() {
		_ = testcontainers.TerminateContainer(ctr)
	})

	natsURL, err := ctr.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("nats connection string: %v", err)
	}
	return ctr, natsURL
}

// StartRedis starts an ephemeral Redis container and returns a connected client
// and its connection URL.
func StartRedis(t *testing.T) (*goredis.Client, string) {
	t.Helper()
	RequireDocker(t)

	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		t.Fatalf("start redis container: %v", err)
	}
	t.Cleanup(func() {
		_ = testcontainers.TerminateContainer(ctr)
	})

	connStr, err := ctr.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("redis connection string: %v", err)
	}

	opts, err := goredis.ParseURL(connStr)
	if err != nil {
		t.Fatalf("parse redis url %q: %v", connStr, err)
	}
	client := goredis.NewClient(opts)
	t.Cleanup(func() {
		_ = client.Close()
	})

	return client, connStr
}
