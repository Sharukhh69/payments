BEGIN;

CREATE TABLE processed_events (
    event_id     UUID        PRIMARY KEY,
    event_type   TEXT        NOT NULL,
    subject      TEXT        NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE dead_letters (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    event_id      UUID        NOT NULL UNIQUE,
    event_type    TEXT        NOT NULL,
    subject       TEXT        NOT NULL,
    payload       JSONB       NOT NULL,
    attempt_count INT         NOT NULL DEFAULT 1,
    last_error    TEXT        NOT NULL,
    status        TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'resolved')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at   TIMESTAMPTZ
);

CREATE INDEX dead_letters_status_created_idx
    ON dead_letters (status, created_at DESC);

COMMIT;
