BEGIN;

DROP INDEX entries_account_id_id_idx;
CREATE INDEX entries_account_id_idx ON entries (account_id);

DELETE FROM accounts
WHERE kind = 'system'
  AND name = 'settlement'
  AND currency IN ('USD', 'EUR', 'GBP', 'JPY');

DROP INDEX accounts_system_name_currency_idx;
DROP INDEX accounts_wallet_owner_currency_idx;

ALTER TABLE accounts
    DROP CONSTRAINT accounts_kind_owner_check;

ALTER TABLE accounts
    DROP COLUMN kind;

DROP TYPE account_kind;

COMMIT;
