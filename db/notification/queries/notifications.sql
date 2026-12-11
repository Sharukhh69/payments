-- name: HasProcessedEvent :one
SELECT EXISTS (
    SELECT 1 FROM processed_events WHERE event_id = $1
);

-- name: MarkEventProcessed :exec
INSERT INTO processed_events (event_id, event_type, subject)
VALUES ($1, $2, $3)
ON CONFLICT (event_id) DO NOTHING;

-- name: UpsertDeadLetter :one
INSERT INTO dead_letters (event_id, event_type, subject, payload, attempt_count, last_error)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (event_id) DO UPDATE
SET attempt_count = EXCLUDED.attempt_count,
    last_error    = EXCLUDED.last_error,
    status        = 'pending',
    resolved_at   = NULL,
    updated_at    = now()
RETURNING id, event_id, event_type, subject, payload, attempt_count, last_error, status, created_at, updated_at, resolved_at;

-- name: GetDeadLetter :one
SELECT id, event_id, event_type, subject, payload, attempt_count, last_error, status, created_at, updated_at, resolved_at
FROM dead_letters
WHERE id = $1;

-- name: ListDeadLetters :many
SELECT id, event_id, event_type, subject, payload, attempt_count, last_error, status, created_at, updated_at, resolved_at
FROM dead_letters
WHERE (sqlc.arg(status)::text = '' OR status = sqlc.arg(status)::text)
ORDER BY created_at DESC
LIMIT sqlc.arg(lim)
OFFSET sqlc.arg(off);

-- name: ListPendingDeadLetters :many
SELECT id, event_id, event_type, subject, payload, attempt_count, last_error, status, created_at, updated_at, resolved_at
FROM dead_letters
WHERE status = 'pending'
ORDER BY created_at ASC
LIMIT $1;

-- name: MarkDeadLetterResolved :one
UPDATE dead_letters
SET status      = 'resolved',
    resolved_at = now(),
    updated_at  = now()
WHERE id = $1
RETURNING id, event_id, event_type, subject, payload, attempt_count, last_error, status, created_at, updated_at, resolved_at;

-- name: RecordDeadLetterRetryFailure :one
UPDATE dead_letters
SET attempt_count = attempt_count + 1,
    last_error    = $2,
    updated_at    = now()
WHERE id = $1
RETURNING id, event_id, event_type, subject, payload, attempt_count, last_error, status, created_at, updated_at, resolved_at;
