BEGIN;

DROP TABLE IF EXISTS holds;

DELETE FROM accounts
WHERE kind = 'system'
  AND name = 'holds'
  AND currency IN ('USD', 'EUR', 'GBP', 'JPY');

ALTER TABLE accounts
    DROP COLUMN frozen;

COMMIT;
