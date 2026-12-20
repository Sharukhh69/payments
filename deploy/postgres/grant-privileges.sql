-- Idempotent least-privilege grants applied after migrations.
-- Usage with psql:
--   psql "postgres://payments:payments@localhost:5432/postgres?sslmode=disable" -f deploy/postgres/grant-privileges.sql

\connect wallet
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO wallet_app, reconcile_ro;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE accounts, holds, idempotency_keys, outbox TO wallet_app;
GRANT SELECT ON TABLE account_balances TO wallet_app;
-- Append-only ledger: never allow UPDATE, DELETE, or TRUNCATE at the role level.
GRANT SELECT, INSERT ON TABLE transactions, entries TO wallet_app;
REVOKE UPDATE, DELETE, TRUNCATE ON TABLE transactions, entries FROM wallet_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO wallet_app;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO reconcile_ro;

\connect transfer
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO transfer_app, reconcile_ro;
GRANT SELECT, INSERT, UPDATE ON TABLE transfers, outbox TO transfer_app;
-- Append-only saga/risk audit logs.
GRANT SELECT, INSERT ON TABLE transfer_steps, risk_assessments TO transfer_app;
REVOKE UPDATE, DELETE, TRUNCATE ON TABLE transfer_steps, risk_assessments FROM transfer_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO transfer_app;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO reconcile_ro;

\connect auth
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO auth_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE users, refresh_tokens TO auth_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO auth_app;

\connect notification
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO notification_app;
GRANT SELECT, INSERT, UPDATE ON TABLE notifications, webhooks, webhook_deliveries TO notification_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO notification_app;

\connect reconciliation
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO reconcile_ro;
GRANT SELECT, INSERT, UPDATE ON TABLE reconciliation_runs TO reconcile_ro;
GRANT SELECT, INSERT ON TABLE reconciliation_discrepancies TO reconcile_ro;
REVOKE UPDATE, DELETE, TRUNCATE ON TABLE reconciliation_discrepancies FROM reconcile_ro;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO reconcile_ro;
