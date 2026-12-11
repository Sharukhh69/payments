package wallet

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
)

func enqueueEvent(
	ctx context.Context,
	q *walletdb.Queries,
	subject string,
	eventType string,
	aggregateID uuid.UUID,
	data any,
) error {
	ev, err := events.NewContext(ctx, eventType, aggregateID, data)
	if err != nil {
		return err
	}

	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal outbox event: %w", err)
	}

	if err := q.EnqueueOutbox(ctx, walletdb.EnqueueOutboxParams{
		ID:      ev.ID,
		Subject: subject,
		Payload: payload,
	}); err != nil {
		return fmt.Errorf("enqueue outbox: %w", err)
	}
	return nil
}
