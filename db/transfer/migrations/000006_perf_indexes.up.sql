BEGIN;

CREATE INDEX IF NOT EXISTS transfers_updated_at_idx
    ON transfers (updated_at);

CREATE INDEX IF NOT EXISTS transfers_created_at_idx
    ON transfers (created_at);

CREATE INDEX IF NOT EXISTS transfers_user_created_idx
    ON transfers (user_id, created_at DESC);

COMMIT;
