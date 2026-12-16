BEGIN;

INSERT INTO accounts (kind, name, currency, normal_balance)
VALUES
    ('system', 'settlement', 'INR', 'debit'),
    ('system', 'holds', 'INR', 'credit'),
    ('system', 'fx_clearing', 'USD', 'debit'),
    ('system', 'fx_clearing', 'EUR', 'debit'),
    ('system', 'fx_clearing', 'GBP', 'debit'),
    ('system', 'fx_clearing', 'JPY', 'debit'),
    ('system', 'fx_clearing', 'INR', 'debit')
ON CONFLICT (name, currency) WHERE kind = 'system' DO NOTHING;

COMMIT;
