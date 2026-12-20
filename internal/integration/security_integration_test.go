package integration_test

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sharukhh69/payment/internal/platform/testutil"
)

func TestIntegration_LeastPrivilegeRoles(t *testing.T) {
	pools, dsns := testutil.StartPostgresMultiDB(t, "wallet", "transfer")
	walletAdmin := pools["wallet"]
	transferAdmin := pools["transfer"]
	ctx := context.Background()

	// Create least-privilege roles.
	if _, err := walletAdmin.Exec(ctx, `
		CREATE ROLE wallet_app LOGIN PASSWORD 'wallet_app_test' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
		CREATE ROLE reconcile_ro LOGIN PASSWORD 'reconcile_ro_test' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
		GRANT CONNECT ON DATABASE wallet TO wallet_app, reconcile_ro;
		GRANT CONNECT ON DATABASE transfer TO reconcile_ro;

		REVOKE ALL ON SCHEMA public FROM PUBLIC;
		GRANT USAGE ON SCHEMA public TO wallet_app, reconcile_ro;
		GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE accounts, holds, idempotency_keys, outbox TO wallet_app;
		GRANT SELECT ON TABLE account_balances TO wallet_app;
		GRANT SELECT, INSERT ON TABLE transactions, entries TO wallet_app;
		REVOKE UPDATE, DELETE, TRUNCATE ON TABLE transactions, entries FROM wallet_app;
		GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO wallet_app;
		GRANT SELECT ON ALL TABLES IN SCHEMA public TO reconcile_ro;
	`); err != nil {
		t.Fatalf("provision wallet roles: %v", err)
	}

	if _, err := transferAdmin.Exec(ctx, `
		REVOKE ALL ON SCHEMA public FROM PUBLIC;
		GRANT USAGE ON SCHEMA public TO reconcile_ro;
		GRANT SELECT ON ALL TABLES IN SCHEMA public TO reconcile_ro;
	`); err != nil {
		t.Fatalf("provision transfer roles: %v", err)
	}

	walletAppDSN := withUserPass(t, dsns["wallet"], "wallet_app", "wallet_app_test")
	walletAppConn, err := pgx.Connect(ctx, walletAppDSN)
	if err != nil {
		t.Fatalf("connect as wallet_app: %v", err)
	}
	defer func() { _ = walletAppConn.Close(ctx) }()

	// wallet_app can INSERT and SELECT ledger entries.
	acctID := uuid.New()
	txID := uuid.New()
	if _, err := walletAppConn.Exec(ctx, `
		INSERT INTO accounts (id, kind, owner_id, name, currency, normal_balance)
		VALUES ($1, 'wallet', $2, 'checking', 'USD', 'credit')
	`, acctID, uuid.New()); err != nil {
		t.Fatalf("wallet_app insert account: %v", err)
	}

	// Settle a valid balanced transaction as wallet_app.
	tx, err := walletAppConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	var settleID uuid.UUID
	if err := walletAppConn.QueryRow(ctx, `SELECT id FROM accounts WHERE kind='system' AND name='settlement' AND currency='USD'`).Scan(&settleID); err != nil {
		t.Fatalf("select settlement account: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO transactions (id, description) VALUES ($1, 'deposit')`, txID); err != nil {
		t.Fatalf("wallet_app insert transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES ($1, $2, 'debit', 1000, 'USD'), ($1, $3, 'credit', 1000, 'USD')
	`, txID, settleID, acctID); err != nil {
		t.Fatalf("wallet_app insert entries: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("wallet_app commit ledger tx: %v", err)
	}

	// wallet_app MUST NOT be able to UPDATE or DELETE append-only ledger tables (SQLSTATE 42501).
	_, err = walletAppConn.Exec(ctx, `UPDATE entries SET amount = 9999 WHERE transaction_id = $1`, txID)
	assertSQLState(t, err, "42501", "wallet_app UPDATE entries")

	_, err = walletAppConn.Exec(ctx, `DELETE FROM transactions WHERE id = $1`, txID)
	assertSQLState(t, err, "42501", "wallet_app DELETE transactions")

	// reconcile_ro can SELECT, and MUST NOT mutate financial tables.
	reconWalletDSN := withUserPass(t, dsns["wallet"], "reconcile_ro", "reconcile_ro_test")
	reconConn, err := pgx.Connect(ctx, reconWalletDSN)
	if err != nil {
		t.Fatalf("connect as reconcile_ro: %v", err)
	}
	defer func() { _ = reconConn.Close(ctx) }()

	var count int
	if err := reconConn.QueryRow(ctx, `SELECT count(*) FROM entries`).Scan(&count); err != nil {
		t.Fatalf("reconcile_ro SELECT entries: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 entries, got %d", count)
	}

	_, err = reconConn.Exec(ctx, `INSERT INTO transactions (id, description) VALUES ($1, 'rogue')`, uuid.New())
	assertSQLState(t, err, "42501", "reconcile_ro INSERT transactions")
}

func withUserPass(t *testing.T, rawDSN, user, pass string) string {
	t.Helper()
	u, err := url.Parse(rawDSN)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(user, pass)
	return u.String()
}

func assertSQLState(t *testing.T, err error, wantCode, label string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected error with SQLSTATE %s, got nil", label, wantCode)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("%s: expected *pgconn.PgError, got %T: %v", label, err, err)
	}
	if pgErr.Code != wantCode {
		t.Fatalf("%s: got SQLSTATE %s (%s), want %s", label, pgErr.Code, pgErr.Message, wantCode)
	}
}
