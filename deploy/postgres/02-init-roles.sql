-- Runs once when the Postgres data volume is first created.
-- Creates dedicated non-superuser least-privilege runtime roles.
-- Override passwords in production via ALTER ROLE or external secret management.

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'wallet_app') THEN
        CREATE ROLE wallet_app LOGIN PASSWORD 'wallet_app_dev' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'transfer_app') THEN
        CREATE ROLE transfer_app LOGIN PASSWORD 'transfer_app_dev' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'auth_app') THEN
        CREATE ROLE auth_app LOGIN PASSWORD 'auth_app_dev' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'notification_app') THEN
        CREATE ROLE notification_app LOGIN PASSWORD 'notification_app_dev' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'reconcile_ro') THEN
        CREATE ROLE reconcile_ro LOGIN PASSWORD 'reconcile_ro_dev' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    END IF;
END
$$;

GRANT CONNECT ON DATABASE wallet TO wallet_app, reconcile_ro;
GRANT CONNECT ON DATABASE transfer TO transfer_app, reconcile_ro;
GRANT CONNECT ON DATABASE auth TO auth_app;
GRANT CONNECT ON DATABASE notification TO notification_app;
GRANT CONNECT ON DATABASE reconciliation TO reconcile_ro;
