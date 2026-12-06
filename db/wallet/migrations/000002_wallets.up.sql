BEGIN;

CREATE TYPE account_kind AS ENUM ('wallet', 'system');

ALTER TABLE accounts
    ADD COLUMN kind account_kind NOT NULL DEFAULT 'wallet';

UPDATE accounts
SET kind = 'system'
WHERE owner_id IS NULL;

ALTER TABLE accounts
    ALTER COLUMN kind DROP DEFAULT;

ALTER TABLE accounts
    ADD CONSTRAINT accounts_kind_owner_check
    CHECK ((kind = 'wallet') = (owner_id IS NOT NULL));

CREATE UNIQUE INDEX accounts_wallet_owner_currency_idx
    ON accounts (owner_id, currency)
    WHERE kind = 'wallet';

CREATE UNIQUE INDEX accounts_system_name_currency_idx
    ON accounts (name, currency)
    WHERE kind = 'system';

INSERT INTO accounts (kind, name, currency, normal_balance)
VALUES
    ('system', 'settlement', 'USD', 'debit'),
    ('system', 'settlement', 'EUR', 'debit'),
    ('system', 'settlement', 'GBP', 'debit'),
    ('system', 'settlement', 'JPY', 'debit')
ON CONFLICT (name, currency) WHERE kind = 'system' DO NOTHING;

DROP INDEX entries_account_id_idx;
CREATE INDEX entries_account_id_id_idx ON entries (account_id, id);

COMMIT;
