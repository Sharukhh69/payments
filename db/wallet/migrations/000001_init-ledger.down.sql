BEGIN;

DROP VIEW IF EXISTS account_balances;

DROP TRIGGER IF EXISTS entries_append_only ON entries;
DROP TRIGGER IF EXISTS transactions_append_only ON transactions;
DROP FUNCTION IF EXISTS forbid_ledger_changes();

DROP TRIGGER IF EXISTS entries_balanced ON entries;
DROP TRIGGER IF EXISTS transactions_balanced ON transactions;
DROP FUNCTION IF EXISTS check_transaction_balanced();

DROP TABLE IF EXISTS entries;
DROP TABLE IF EXISTS transactions;
DROP TABLE IF EXISTS accounts;

DROP TYPE IF EXISTS entry_direction;

COMMIT;
