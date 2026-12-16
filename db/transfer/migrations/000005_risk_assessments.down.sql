BEGIN;

DROP TABLE IF EXISTS transfer_risk_assessments;

ALTER TABLE transfers
    DROP CONSTRAINT IF EXISTS transfers_state_check;

ALTER TABLE transfers
    ADD CONSTRAINT transfers_state_check
    CHECK (state IN ('pending', 'funds_held', 'completed', 'compensating', 'reversed', 'failed'));

COMMIT;
