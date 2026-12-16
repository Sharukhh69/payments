package transfer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/testutil"
	"github.com/sharukhh69/payment/internal/risk"
	"github.com/sharukhh69/payment/internal/transfer"
)

func TestTransferRiskIntegration_AllowDeclineIdempotencyAndReview(t *testing.T) {
	pool, _ := testutil.StartPostgres(t, "transfer")
	store := transfer.NewStore(pool)
	ctx := context.Background()

	cfg := risk.DefaultConfig()
	cfg.SingleTransferReview = 5_000_00
	cfg.SingleTransferMax = 10_000_00
	cfg.VelocityWindow = time.Minute
	cfg.VelocityMaxCount = 2
	cfg.RepeatRecipientMaxCount = 0

	vel := risk.NewMemoryVelocityStore()
	engine := risk.NewEngine(cfg, vel)

	recWallet := &recordingWalletClient{}
	logger := logging.New(logging.Options{Service: "transfer-risk-test", Level: -4, Out: io.Discard})
	orch := transfer.NewOrchestrator(store, recWallet, logger)

	h := transfer.NewHandler(store, orch)
	h.SetRiskEvaluator(engine)

	pub, priv := generateTestEd25519Keys(t)
	verifier, err := authn.NewVerifier(pub)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux, verifier)

	userID := uuid.New()
	token := issueTestToken(t, priv, userID)
	fromID := uuid.New()
	toID := uuid.New()

	postTransfer := func(idemKey string, amount int64) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"from_wallet_id": fromID.String(),
			"to_wallet_id":   toID.String(),
			"amount":         amount,
			"currency":       "USD",
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/transfers", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", idemKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Clean transfer ($100.00) -> allow -> saga moves funds.
	recAllow := postTransfer("risk-allow-1", 100_00)
	if recAllow.Code != http.StatusAccepted {
		t.Fatalf("allow status = %d, body = %s", recAllow.Code, recAllow.Body.String())
	}
	var allowedResp struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(recAllow.Body.Bytes(), &allowedResp)

	// Replay allowed transfer -> does NOT increment velocity count.
	recAllowReplay := postTransfer("risk-allow-1", 100_00)
	if recAllowReplay.Code != http.StatusAccepted || recAllowReplay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("allow replay = %d, headers = %v", recAllowReplay.Code, recAllowReplay.Header())
	}

	orch.RunOnce(ctx)
	orch.RunOnce(ctx)
	trAllow, err := store.GetByID(ctx, userID, allowedResp.ID)
	if err != nil || trAllow.State != string(transfer.StateCompleted) {
		t.Fatalf("allowed transfer state = %q, err = %v", trAllow.State, err)
	}
	raAllow, err := store.GetRiskAssessment(ctx, allowedResp.ID)
	if err != nil || raAllow.Decision != "allow" {
		t.Fatalf("risk assessment = (%+v, %v), want allow", raAllow, err)
	}

	// 2. Amount threshold breach ($15,000.00 > $10,000.00) -> 422 decline, zero wallet calls.
	recWallet.held = false
	recDecline := postTransfer("risk-decline-1", 15_000_00)
	if recDecline.Code != http.StatusUnprocessableEntity {
		t.Fatalf("decline status = %d, want 422, body = %s", recDecline.Code, recDecline.Body.String())
	}
	if recWallet.held {
		t.Fatal("wallet Hold must not be called for risk-declined transfer")
	}

	// Replay declined transfer -> 422 + Idempotent-Replayed.
	recDeclineReplay := postTransfer("risk-decline-1", 15_000_00)
	if recDeclineReplay.Code != http.StatusUnprocessableEntity || recDeclineReplay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("decline replay = %d, headers = %v", recDeclineReplay.Code, recDeclineReplay.Header())
	}

	// 3. Review threshold ($6,000.00) -> pending_review -> approve -> completed.
	// Reset velocity window by using a fresh userID.
	reviewerToken := issueTestToken(t, priv, uuid.New())
	user2 := uuid.New()
	token2 := issueTestToken(t, priv, user2)
	bodyRev, _ := json.Marshal(map[string]any{
		"from_wallet_id": fromID.String(),
		"to_wallet_id":   toID.String(),
		"amount":         6_000_00,
		"currency":       "USD",
	})
	reqRev := httptest.NewRequest(http.MethodPost, "/v1/transfers", bytes.NewReader(bodyRev))
	reqRev.Header.Set("Authorization", "Bearer "+token2)
	reqRev.Header.Set("Idempotency-Key", "risk-review-1")
	reqRev.Header.Set("Content-Type", "application/json")
	recRev := httptest.NewRecorder()
	mux.ServeHTTP(recRev, reqRev)
	if recRev.Code != http.StatusAccepted {
		t.Fatalf("review status = %d, body = %s", recRev.Code, recRev.Body.String())
	}
	var revResp struct {
		ID    uuid.UUID `json:"id"`
		State string    `json:"state"`
	}
	_ = json.Unmarshal(recRev.Body.Bytes(), &revResp)
	if revResp.State != string(transfer.StatePendingReview) {
		t.Fatalf("state = %q, want pending_review", revResp.State)
	}

	// Approve via POST /v1/transfers/{id}/review.
	appBody := `{"action":"approve","note":"verified source of funds"}`
	reqApp := httptest.NewRequest(http.MethodPost, "/v1/transfers/"+revResp.ID.String()+"/review", bytes.NewBufferString(appBody))
	reqApp.Header.Set("Authorization", "Bearer "+reviewerToken)
	reqApp.Header.Set("Content-Type", "application/json")
	recApp := httptest.NewRecorder()
	mux.ServeHTTP(recApp, reqApp)
	if recApp.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body = %s", recApp.Code, recApp.Body.String())
	}
	orch.RunOnce(ctx)
	orch.RunOnce(ctx)
	trRev, err := store.GetByID(ctx, user2, revResp.ID)
	if err != nil || trRev.State != string(transfer.StateCompleted) {
		t.Fatalf("approved transfer state = %q, err = %v", trRev.State, err)
	}
}
