BEGIN;

ALTER TABLE transfers
    ADD COLUMN target_amount BIGINT CHECK (target_amount IS NULL OR target_amount > 0),
    ADD COLUMN target_currency TEXT CHECK (target_currency IS NULL OR target_currency ~ '^[A-Z]{3}$'),
    ADD COLUMN fx_rate TEXT,
    ADD COLUMN fx_rate_micros BIGINT CHECK (fx_rate_micros IS NULL OR fx_rate_micros > 0);

COMMIT;
