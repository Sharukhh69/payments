BEGIN;

ALTER TABLE transfers
    DROP COLUMN IF EXISTS fx_rate_micros,
    DROP COLUMN IF EXISTS fx_rate,
    DROP COLUMN IF EXISTS target_currency,
    DROP COLUMN IF EXISTS target_amount;

COMMIT;
