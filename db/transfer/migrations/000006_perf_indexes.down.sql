BEGIN;

DROP INDEX IF EXISTS transfers_user_created_idx;
DROP INDEX IF EXISTS transfers_created_at_idx;
DROP INDEX IF EXISTS transfers_updated_at_idx;

COMMIT;
