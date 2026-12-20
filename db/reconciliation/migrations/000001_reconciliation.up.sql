BEGIN;

CREATE TABLE reconciliation_runs (
    id                 UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    window_start       TIMESTAMPTZ NOT NULL,
    window_end         TIMESTAMPTZ NOT NULL,
    started_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at       TIMESTAMPTZ,
    status             TEXT        NOT NULL CHECK (status IN ('running', 'clean', 'discrepancy', 'failed')),
    checked_accounts   INT         NOT NULL DEFAULT 0,
    checked_transfers  INT         NOT NULL DEFAULT 0,
    checked_holds      INT         NOT NULL DEFAULT 0,
    discrepancy_count  INT         NOT NULL DEFAULT 0,
    error_message      TEXT
);

CREATE INDEX reconciliation_runs_started_at_idx ON reconciliation_runs (started_at DESC);
CREATE INDEX reconciliation_runs_window_idx ON reconciliation_runs (window_start, window_end);

CREATE TABLE reconciliation_discrepancies (
    id                UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id            UUID        NOT NULL REFERENCES reconciliation_runs (id) ON DELETE CASCADE,
    check_type        TEXT        NOT NULL,
    severity          TEXT        NOT NULL CHECK (severity IN ('critical', 'warning')),
    currency          TEXT        NOT NULL,
    expected_amount   BIGINT      NOT NULL,
    actual_amount     BIGINT      NOT NULL,
    delta_amount      BIGINT      NOT NULL,
    entity_id         TEXT        NOT NULL,
    details           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    resolution_status TEXT        NOT NULL DEFAULT 'open' CHECK (resolution_status IN ('open', 'acknowledged', 'resolved')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX reconciliation_discrepancies_run_id_idx ON reconciliation_discrepancies (run_id);
CREATE INDEX reconciliation_discrepancies_status_idx ON reconciliation_discrepancies (resolution_status) WHERE resolution_status = 'open';

COMMIT;
