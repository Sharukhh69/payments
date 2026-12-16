BEGIN;

ALTER TABLE transfers
    DROP CONSTRAINT IF EXISTS transfers_state_check;

ALTER TABLE transfers
    ADD CONSTRAINT transfers_state_check
    CHECK (state IN ('pending', 'pending_review', 'funds_held', 'completed', 'compensating', 'reversed', 'failed', 'declined'));

CREATE TABLE transfer_risk_assessments (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    transfer_id  UUID        NOT NULL UNIQUE REFERENCES transfers (id) ON DELETE CASCADE,
    decision     TEXT        NOT NULL CHECK (decision IN ('allow', 'review', 'decline')),
    score        INT         NOT NULL CHECK (score >= 0 AND score <= 100),
    reasons      JSONB       NOT NULL DEFAULT '[]'::jsonb,
    evaluated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    reviewed_by  UUID,
    review_action TEXT       CHECK (review_action IS NULL OR review_action IN ('approved', 'rejected')),
    review_note  TEXT,
    reviewed_at  TIMESTAMPTZ
);

CREATE INDEX transfer_risk_assessments_decision_idx
    ON transfer_risk_assessments (decision, evaluated_at DESC);

COMMIT;
