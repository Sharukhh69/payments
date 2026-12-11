BEGIN;

CREATE TABLE transfers (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         UUID        NOT NULL,
    idempotency_key TEXT        NOT NULL,
    from_wallet_id  UUID        NOT NULL,
    to_wallet_id    UUID        NOT NULL,
    amount          BIGINT      NOT NULL CHECK (amount > 0),
    currency        TEXT        NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    state           TEXT        NOT NULL CHECK (state IN ('pending', 'funds_held', 'completed', 'compensating', 'reversed', 'failed')),
    failure_reason  TEXT,
    attempts        INT         NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    version         INT         NOT NULL DEFAULT 1,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, idempotency_key)
);

CREATE INDEX transfers_unfinished_idx
    ON transfers (next_attempt_at)
    WHERE state IN ('pending', 'funds_held', 'compensating');

CREATE TABLE transfer_steps (
    id          BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transfer_id UUID        NOT NULL REFERENCES transfers (id) ON DELETE CASCADE,
    from_state  TEXT        NOT NULL,
    to_state    TEXT        NOT NULL,
    reason      TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX transfer_steps_transfer_id_idx ON transfer_steps (transfer_id, id);

COMMIT;
