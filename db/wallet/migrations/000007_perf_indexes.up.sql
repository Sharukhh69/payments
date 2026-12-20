BEGIN;

CREATE INDEX IF NOT EXISTS entries_created_at_idx
    ON entries (created_at);

CREATE INDEX IF NOT EXISTS holds_created_at_idx
    ON holds (created_at);

CREATE INDEX IF NOT EXISTS holds_settled_at_idx
    ON holds (settled_at)
    WHERE settled_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS holds_status_held_idx
    ON holds (status)
    WHERE status = 'held';

COMMIT;
