package outbox_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/natsx"
	"github.com/sharukhh69/payment/internal/platform/outbox"
	"github.com/sharukhh69/payment/internal/platform/postgres"
)

func TestRelayPublishAndDeduplication(t *testing.T) {
	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	natsURL := os.Getenv("NATS_TEST_URL")
	if dsn == "" || natsURL == "" {
		t.Skip("WALLET_TEST_DATABASE_URL or NATS_TEST_URL not set")
	}

	ctx := context.Background()
	pool, err := postgres.NewPool(ctx, dsn, 10)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	logger := logging.New(logging.Options{Service: "outbox-test", Level: slog.LevelError, Out: io.Discard})
	nc, js, err := natsx.Connect(natsURL, "outbox-test", logger)
	if err != nil {
		t.Fatalf("natsx.Connect: %v", err)
	}
	t.Cleanup(nc.Close)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	tableName := "outbox_test_" + suffix
	streamName := "OUTBOX_TEST_" + suffix
	subject := "outboxtest." + suffix + ".ev"

	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE TABLE %s (
			seq          BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			id           UUID        UNIQUE NOT NULL,
			subject      TEXT        NOT NULL,
			payload      JSON        NOT NULL,
			created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
			published_at TIMESTAMPTZ
		)
	`, tableName)); err != nil {
		t.Fatalf("create test outbox table: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP TABLE IF EXISTS %s`, tableName))
	})

	stream, err := natsx.EnsureStream(ctx, js, jetstream.StreamConfig{
		Name:       streamName,
		Subjects:   []string{subject},
		Storage:    jetstream.MemoryStorage,
		Duplicates: 2 * time.Minute,
	}, logger)
	if err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}
	t.Cleanup(func() {
		_ = js.DeleteStream(context.Background(), streamName)
	})

	evID, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("NewV7: %v", err)
	}
	payload := []byte(`{"hello":"world"}`)

	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s (id, subject, payload) VALUES ($1, $2, $3)
	`, tableName), evID, subject, payload); err != nil {
		t.Fatalf("insert outbox row: %v", err)
	}

	relay := outbox.NewRelay(pool, js, logger, outbox.WithTable(tableName))
	n, err := relay.PublishBatch(ctx)
	if err != nil {
		t.Fatalf("PublishBatch(1): %v", err)
	}
	if n != 1 {
		t.Fatalf("published = %d, want 1", n)
	}

	// Simulate crash before published_at was persisted: reset published_at = NULL
	// and re-publish the same event ID. JetStream must deduplicate by Nats-Msg-Id.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET published_at = NULL WHERE id = $1`, tableName), evID); err != nil {
		t.Fatalf("reset published_at: %v", err)
	}

	n, err = relay.PublishBatch(ctx)
	if err != nil {
		t.Fatalf("PublishBatch(2): %v", err)
	}
	if n != 1 {
		t.Fatalf("re-published = %d, want 1", n)
	}

	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream.Info: %v", err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("stream message count = %d, want 1 (deduplicated)", info.State.Msgs)
	}
}
