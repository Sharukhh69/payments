package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/natsx"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

func main() {
	natsURL := os.Getenv("NATS_URL")
	if natsURL == "" {
		natsURL = "nats://localhost:4222"
	}

	logger := logging.New(logging.Options{
		Service: "eventlog",
		Version: "dev",
		Level:   slog.LevelInfo,
		Format:  "text",
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	nc, js, err := natsx.Connect(natsURL, "eventlog", logger)
	if err != nil {
		logger.Error("connect nats failed", "err", err)
		os.Exit(1)
	}
	defer nc.Close()

	stream, err := natsx.EnsureStream(ctx, js, walletevents.StreamConfig(1), logger)
	if err != nil {
		logger.Error("ensure stream failed", "err", err)
		os.Exit(1)
	}

	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       "eventlog",
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxDeliver:    5,
	})
	if err != nil {
		logger.Error("create consumer failed", "err", err)
		os.Exit(1)
	}

	logger.Info("watching WALLET stream", "consumer", "eventlog")

	cc, err := cons.Consume(func(msg jetstream.Msg) {
		var ev events.Event
		if err := json.Unmarshal(msg.Data(), &ev); err != nil {
			logger.Warn("invalid event payload", "subject", msg.Subject(), "err", err)
			_ = msg.Term()
			return
		}
		fmt.Printf("[%s] id=%s type=%s aggregate=%s data=%s\n",
			ev.OccurredAt.Format(time.RFC3339),
			ev.ID,
			ev.Type,
			ev.AggregateID,
			string(ev.Data),
		)
		_ = msg.Ack()
	})
	if err != nil {
		logger.Error("consume failed", "err", err)
		os.Exit(1)
	}
	defer cc.Stop()

	<-ctx.Done()
	logger.Info("eventlog stopped")
}
