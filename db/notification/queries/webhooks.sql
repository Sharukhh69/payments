-- name: CreateWebhookSubscription :one
INSERT INTO webhook_subscriptions (url, secret, event_types, active)
VALUES ($1, $2, $3, $4)
RETURNING id, url, secret, event_types, active, created_at, updated_at;

-- name: ListWebhookSubscriptions :many
SELECT id, url, secret, event_types, active, created_at, updated_at
FROM webhook_subscriptions
ORDER BY created_at DESC;

-- name: ListActiveWebhookSubscriptions :many
SELECT id, url, secret, event_types, active, created_at, updated_at
FROM webhook_subscriptions
WHERE active = true
ORDER BY created_at ASC;

-- name: DeactivateWebhookSubscription :one
UPDATE webhook_subscriptions
SET active = false,
    updated_at = now()
WHERE id = $1
RETURNING id, url, secret, event_types, active, created_at, updated_at;

-- name: CreateWebhookDelivery :one
INSERT INTO webhook_deliveries (subscription_id, event_id, event_type, payload, max_attempts)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (subscription_id, event_id) DO NOTHING
RETURNING id, subscription_id, event_id, event_type, payload, status, attempts, max_attempts, last_status_code, last_error, next_retry_at, delivered_at, created_at, updated_at;

-- name: ListDueWebhookDeliveries :many
SELECT id, subscription_id, event_id, event_type, payload, status, attempts, max_attempts, last_status_code, last_error, next_retry_at, delivered_at, created_at, updated_at
FROM webhook_deliveries
WHERE status = 'pending' AND next_retry_at <= now()
ORDER BY next_retry_at ASC
LIMIT $1
FOR UPDATE SKIP LOCKED;

-- name: MarkWebhookDelivered :one
UPDATE webhook_deliveries
SET status = 'delivered',
    attempts = attempts + 1,
    last_status_code = $2,
    last_error = NULL,
    delivered_at = now(),
    updated_at = now()
WHERE id = $1
RETURNING id, subscription_id, event_id, event_type, payload, status, attempts, max_attempts, last_status_code, last_error, next_retry_at, delivered_at, created_at, updated_at;

-- name: ScheduleWebhookRetry :one
UPDATE webhook_deliveries
SET attempts = attempts + 1,
    last_status_code = $2,
    last_error = $3,
    next_retry_at = $4,
    updated_at = now()
WHERE id = $1
RETURNING id, subscription_id, event_id, event_type, payload, status, attempts, max_attempts, last_status_code, last_error, next_retry_at, delivered_at, created_at, updated_at;

-- name: MarkWebhookFailed :one
UPDATE webhook_deliveries
SET status = 'failed',
    attempts = attempts + 1,
    last_status_code = $2,
    last_error = $3,
    updated_at = now()
WHERE id = $1
RETURNING id, subscription_id, event_id, event_type, payload, status, attempts, max_attempts, last_status_code, last_error, next_retry_at, delivered_at, created_at, updated_at;

-- name: ListRecentWebhookDeliveries :many
SELECT id, subscription_id, event_id, event_type, payload, status, attempts, max_attempts, last_status_code, last_error, next_retry_at, delivered_at, created_at, updated_at
FROM webhook_deliveries
ORDER BY created_at DESC
LIMIT $1;
