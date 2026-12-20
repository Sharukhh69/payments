package reconciliation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	dto "github.com/prometheus/client_model/go"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
	pgtestutil "github.com/sharukhh69/payment/internal/platform/testutil"
	"github.com/sharukhh69/payment/internal/reconciliation"
	"github.com/sharukhh69/payment/internal/wallet"
)

func discardLogger() *slog.Logger {
	return logging.New(logging.Options{Service: "recon-test", Level: slog.LevelError, Out: io.Discard})
}

func TestIntegration_ReconciliationCleanDiscrepancyAndIdempotent(t *testing.T) {
	pools, _ := pgtestutil.StartPostgresMultiDB(t, "reconciliation", "wallet", "transfer")
	reconPool := pools["reconciliation"]
	walletPool := pools["wallet"]
	transferPool := pools["transfer"]

	ctx := context.Background()
	spanRec := tracetest.NewSpanRecorder()
	tp, err := telemetry.Init(ctx, telemetry.Options{
		ServiceName:   "reconcile-test",
		Enabled:       true,
		SpanProcessor: spanRec,
	})
	if err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	reg := metrics.NewRegistry("reconcile")
	reconMetrics := reconciliation.NewMetrics(reg)
	runner := reconciliation.NewRunner(reconPool, walletPool, transferPool, discardLogger(), reconMetrics, reconciliation.Options{})

	// Set up wallets and execute one same-currency transfer + one FX transfer.
	wStore := wallet.NewStore(walletPool)
	wSvc := wallet.NewService(wStore)
	holdSrv := wallet.NewHoldGRPCServer(wStore)

	userA := uuid.New()
	userB := uuid.New()
	wA, err := wSvc.CreateWallet(ctx, userA.String(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(A): %v", err)
	}
	wB, err := wSvc.CreateWallet(ctx, userB.String(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(B): %v", err)
	}
	wBEUR, err := wSvc.CreateWallet(ctx, userB.String(), "EUR")
	if err != nil {
		t.Fatalf("CreateWallet(B-EUR): %v", err)
	}

	if _, err := wSvc.Deposit(ctx, wA.ID, wallet.Money{Amount: 500_00, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit(A): %v", err)
	}

	// 1) Same-currency USD -> USD transfer ($50.00).
	t1ID := uuid.New()
	if _, err := holdSrv.Hold(ctx, &walletv1.HoldRequest{
		HoldId:   t1ID.String(),
		OwnerId:  userA.String(),
		WalletId: wA.ID.String(),
		Amount:   &walletv1.Money{AmountMinor: 50_00, Currency: "USD"},
	}); err != nil {
		t.Fatalf("Hold(t1): %v", err)
	}
	if _, err := holdSrv.Capture(ctx, &walletv1.CaptureRequest{
		HoldId:     t1ID.String(),
		ToWalletId: wB.ID.String(),
	}); err != nil {
		t.Fatalf("Capture(t1): %v", err)
	}
	if _, err := transferPool.Exec(ctx, `
		INSERT INTO transfers (id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state)
		VALUES ($1, $2, $3, $4, $5, $6, 'USD', 'completed')
	`, t1ID, userA, "idem-1", wA.ID, wB.ID, 50_00); err != nil {
		t.Fatalf("insert transfer t1: %v", err)
	}

	// 2) Cross-currency USD -> EUR FX transfer ($100.00 -> €92.00).
	t2ID := uuid.New()
	if _, err := holdSrv.Hold(ctx, &walletv1.HoldRequest{
		HoldId:   t2ID.String(),
		OwnerId:  userA.String(),
		WalletId: wA.ID.String(),
		Amount:   &walletv1.Money{AmountMinor: 100_00, Currency: "USD"},
	}); err != nil {
		t.Fatalf("Hold(t2): %v", err)
	}
	if _, err := holdSrv.Capture(ctx, &walletv1.CaptureRequest{
		HoldId:            t2ID.String(),
		ToWalletId:        wBEUR.ID.String(),
		TargetCurrency:    "EUR",
		TargetAmountMinor: 92_00,
	}); err != nil {
		t.Fatalf("CaptureFX(t2): %v", err)
	}
	if _, err := transferPool.Exec(ctx, `
		INSERT INTO transfers (id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, target_amount, target_currency, state)
		VALUES ($1, $2, $3, $4, $5, $6, 'USD', $7, 'EUR', 'completed')
	`, t2ID, userA, "idem-2", wA.ID, wBEUR.ID, 100_00, 92_00); err != nil {
		t.Fatalf("insert transfer t2: %v", err)
	}

	windowStart := time.Now().UTC().Add(-1 * time.Hour)
	windowEnd := time.Now().UTC().Add(1 * time.Hour)

	// Scenario 1: Clean Ledger & Transfers.
	report1, err := runner.Run(ctx, windowStart, windowEnd)
	if err != nil {
		t.Fatalf("Runner.Run(clean): %v", err)
	}
	if report1.Status != reconciliation.RunStatusClean || report1.DiscrepancyCount != 0 {
		t.Fatalf("expected clean run with 0 discrepancies, got status=%s count=%d (%+v)",
			report1.Status, report1.DiscrepancyCount, report1.Discrepancies)
	}
	if report1.CheckedTransfers != 2 || report1.CheckedHolds != 2 {
		t.Fatalf("unexpected checked counts: transfers=%d holds=%d", report1.CheckedTransfers, report1.CheckedHolds)
	}

	// Verify OTel spans were emitted.
	spans := spanRec.Ended()
	if !hasSpan(spans, "reconciliation.run") || !hasSpan(spans, "reconciliation.check.fx_clearing") {
		t.Fatalf("expected reconciliation OTel spans, got %d spans", len(spans))
	}

	// Scenario 3: Idempotent / Re-runnable Windows.
	report2, err := runner.Run(ctx, windowStart, windowEnd)
	if err != nil {
		t.Fatalf("Runner.Run(rerun): %v", err)
	}
	if report2.Status != reconciliation.RunStatusClean || report2.DiscrepancyCount != 0 {
		t.Fatalf("expected clean rerun, got status=%s count=%d", report2.Status, report2.DiscrepancyCount)
	}
	if report2.RunID == report1.RunID {
		t.Fatal("expected distinct run IDs for re-runnable audit trail")
	}

	// Scenario 2: Injected Missing Posting in Transfer DB.
	missingID := uuid.New()
	if _, err := transferPool.Exec(ctx, `
		INSERT INTO transfers (id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state)
		VALUES ($1, $2, $3, $4, $5, $6, 'USD', 'completed')
	`, missingID, userA, "idem-missing", wA.ID, wB.ID, 42_50); err != nil {
		t.Fatalf("insert missing transfer: %v", err)
	}

	// Trigger via admin HTTP endpoint as well.
	mux := http.NewServeMux()
	reconciliation.NewHandler(runner).RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	body, _ := json.Marshal(map[string]string{
		"from": windowStart.Format(time.RFC3339),
		"to":   windowEnd.Format(time.RFC3339),
	})
	resp, err := http.Post(srv.URL+"/admin/reconciliation/run", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /admin/reconciliation/run: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}

	var report3 reconciliation.Report
	if err := json.NewDecoder(resp.Body).Decode(&report3); err != nil {
		t.Fatalf("decode report3: %v", err)
	}
	if report3.Status != reconciliation.RunStatusDiscrepancy || report3.DiscrepancyCount != 1 {
		t.Fatalf("expected discrepancy run with 1 discrepancy, got status=%s count=%d (%+v)",
			report3.Status, report3.DiscrepancyCount, report3.Discrepancies)
	}
	d := report3.Discrepancies[0]
	if d.CheckType != reconciliation.CheckMissingLedgerPosting || d.EntityID != missingID.String() {
		t.Fatalf("unexpected discrepancy: %+v", d)
	}
	if d.ExpectedAmount != 42_50 || d.ActualAmount != 0 || d.DeltaAmount != -42_50 {
		t.Fatalf("unexpected discrepancy amounts: expected=%d actual=%d delta=%d",
			d.ExpectedAmount, d.ActualAmount, d.DeltaAmount)
	}

	// Verify GET /admin/reconciliation/runs/{id} returns the persisted discrepancy.
	getResp, err := http.Get(srv.URL + "/admin/reconciliation/runs/" + report3.RunID.String())
	if err != nil {
		t.Fatalf("GET /admin/reconciliation/runs/{id}: %v", err)
	}
	defer getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on GET run, got %d", getResp.StatusCode)
	}
	var fetched reconciliation.Report
	if err := json.NewDecoder(getResp.Body).Decode(&fetched); err != nil {
		t.Fatalf("decode fetched run: %v", err)
	}
	if fetched.DiscrepancyCount != 1 || len(fetched.Discrepancies) != 1 {
		t.Fatalf("expected 1 persisted discrepancy, got %+v", fetched)
	}

	// Verify Prometheus metrics reflect 2 clean runs, 1 discrepancy run, and current=1.
	families, err := reg.PrometheusRegistry().Gather()
	if err != nil {
		t.Fatalf("gather prometheus metrics: %v", err)
	}
	assertMetricValue(t, families, "ledger_discrepancies_current", 1)
	assertCounterLabel(t, families, "reconciliation_runs_total", "status", "clean", 2)
	assertCounterLabel(t, families, "reconciliation_runs_total", "status", "discrepancy", 1)
	assertCounterLabel(t, families, "reconciliation_discrepancies_total", "check_type", reconciliation.CheckMissingLedgerPosting, 1)
}

func hasSpan(spans []sdktrace.ReadOnlySpan, name string) bool {
	for _, s := range spans {
		if s.Name() == name {
			return true
		}
	}
	return false
}

func assertMetricValue(t *testing.T, families []*dto.MetricFamily, name string, want float64) {
	t.Helper()
	for _, f := range families {
		if f.GetName() == name && len(f.GetMetric()) > 0 {
			if got := f.GetMetric()[0].GetGauge().GetValue(); got != want {
				t.Fatalf("metric %s = %v, want %v", name, got, want)
			}
			return
		}
	}
	t.Fatalf("metric %s not found", name)
}

func assertCounterLabel(t *testing.T, families []*dto.MetricFamily, name, labelKey, labelVal string, want float64) {
	t.Helper()
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == labelKey && lp.GetValue() == labelVal {
					if got := m.GetCounter().GetValue(); got != want {
						t.Fatalf("metric %s{%s=%q} = %v, want %v", name, labelKey, labelVal, got, want)
					}
					return
				}
			}
		}
	}
	t.Fatalf("metric %s{%s=%q} not found", name, labelKey, labelVal)
}
