BEGIN;

DROP INDEX IF EXISTS holds_status_held_idx;
DROP INDEX IF EXISTS holds_settled_at_idx;
DROP INDEX IF EXISTS holds_created_at_idx;
DROP INDEX IF EXISTS entries_created_at_idx;

COMMIT;
