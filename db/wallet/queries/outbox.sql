-- name: EnqueueOutbox :exec
INSERT INTO outbox (id, subject, payload)
VALUES ($1, $2, $3);
