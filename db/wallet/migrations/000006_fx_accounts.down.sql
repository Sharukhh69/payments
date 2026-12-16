BEGIN;

-- System accounts are referenced by ledger entries once used; only remove unused ones safely.
DELETE FROM accounts
WHERE kind = 'system'
  AND name = 'fx_clearing'
  AND NOT EXISTS (SELECT 1 FROM entries WHERE account_id = accounts.id);

COMMIT;
