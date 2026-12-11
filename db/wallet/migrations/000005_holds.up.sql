BEGIN;

ALTER TABLE accounts
    ADD COLUMN frozen BOOLEAN NOT NULL DEFAULT false;

INSERT INTO accounts (kind, name, currency, normal_balance)
VALUES
    ('system', 'holds', 'USD', 'credit'),
    ('system', 'holds', 'EUR', 'credit'),
    ('system', 'holds', 'GBP', 'credit'),
    ('system', 'holds', 'JPY', 'credit')
ON CONFLICT (name, currency) WHERE kind = 'system' DO NOTHING;

CREATE TABLE holds (
    id           UUID        PRIMARY KEY,
    wallet_id    UUID        NOT NULL REFERENCES accounts (id),
    amount       BIGINT      NOT NULL CHECK (amount > 0),
    currency     TEXT        NOT NULL,
    status       TEXT        NOT NULL CHECK (status IN ('held', 'captured', 'released')),
    hold_tx_id   UUID        NOT NULL REFERENCES transactions (id),
    to_wallet_id UUID        REFERENCES accounts (id),
    settle_tx_id UUID        REFERENCES transactions (id),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    settled_at   TIMESTAMPTZ,
    CHECK ((status = 'held') = (settle_tx_id IS NULL))
);

COMMIT;
