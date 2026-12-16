package transfer_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sharukhh69/payment/internal/fx"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/testutil"
	"github.com/sharukhh69/payment/internal/transfer"
	"github.com/sharukhh69/payment/internal/transfer/transferdb"
)

type recordingWalletClient struct {
	mu          sync.Mutex
	held        bool
	released    bool
	captureFX   bool
	captureErr  error
	targetAmt   int64
	targetCurr  string
	captureSame bool
}

func (r *recordingWalletClient) Hold(_ context.Context, _, _, _ uuid.UUID, _ int64, _ string) error {
	r.mu.Lock()
	r.held = true
	r.mu.Unlock()
	return nil
}

func (r *recordingWalletClient) Capture(_ context.Context, _, _ uuid.UUID) error {
	r.mu.Lock()
	r.captureSame = true
	err := r.captureErr
	r.mu.Unlock()
	return err
}

func (r *recordingWalletClient) CaptureFX(_ context.Context, _, _ uuid.UUID, targetAmount int64, targetCurrency string) error {
	r.mu.Lock()
	r.captureFX = true
	r.targetAmt = targetAmount
	r.targetCurr = targetCurrency
	err := r.captureErr
	r.mu.Unlock()
	return err
}

func (r *recordingWalletClient) Release(_ context.Context, _ uuid.UUID) error {
	r.mu.Lock()
	r.released = true
	r.mu.Unlock()
	return nil
}

func TestFXWalletClientInterface(t *testing.T) {
	t.Parallel()

	var client transfer.WalletClient = &recordingWalletClient{}
	fxClient, ok := client.(transfer.FXWalletClient)
	if !ok {
		t.Fatal("expected recordingWalletClient to implement transfer.FXWalletClient")
	}

	err := fxClient.CaptureFX(context.Background(), uuid.New(), uuid.New(), 9200, "EUR")
	if err != nil {
		t.Fatalf("CaptureFX: %v", err)
	}

	rec := client.(*recordingWalletClient)
	if !rec.captureFX || rec.targetAmt != 9200 || rec.targetCurr != "EUR" {
		t.Fatalf("unexpected captureFX call: %+v", rec)
	}

	now := time.Now().UTC()
	tr := transferdb.Transfer{
		ID:             uuid.New(),
		Amount:         10000,
		Currency:       "USD",
		TargetAmount:   pgtype.Int8{Int64: 9200, Valid: true},
		TargetCurrency: pgtype.Text{String: "EUR", Valid: true},
		FxRate:         pgtype.Text{String: "0.920000", Valid: true},
		FxRateMicros:   pgtype.Int8{Int64: 920000, Valid: true},
		QuotedAt:       &now,
		CreatedAt:      now,
	}
	if tr.TargetAmount.Int64 != 9200 || tr.TargetCurrency.String != "EUR" || tr.QuotedAt == nil {
		t.Fatalf("unexpected Transfer FX fields: %+v", tr)
	}
}

func TestFXEndpoints_Unit(t *testing.T) {
	t.Parallel()

	provider := fx.NewStaticProvider()
	h := transfer.NewHandler(nil, nil)
	h.SetFXProvider(provider)

	mux := http.NewServeMux()
	// Wrap with a test authn verifier? No, test with authn.WithUserID or RegisterRoutes?
	// RegisterRoutes requires authn.Verifier; let's test via a nil-verifier? authn.Require rejects nil verifier.
	// Instead, verify with a real Ed25519 test keypair & authn.Verifier!
	pub, priv := generateTestEd25519Keys(t)
	verifier, err := authn.NewVerifier(pub)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	h.RegisterRoutes(mux, verifier)
	token := issueTestToken(t, priv, uuid.New())

	// 1. GET /v1/fx/rates?from=USD&to=EUR
	req := httptest.NewRequest(http.MethodGet, "/v1/fx/rates?from=USD&to=EUR", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/fx/rates status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 2. POST /v1/fx/quote (10000 USD -> 9200 EUR)
	body := `{"from_currency":"USD","to_currency":"EUR","amount":10000}`
	qReq := httptest.NewRequest(http.MethodPost, "/v1/fx/quote", bytes.NewBufferString(body))
	qReq.Header.Set("Authorization", "Bearer "+token)
	qReq.Header.Set("Content-Type", "application/json")
	qRec := httptest.NewRecorder()
	mux.ServeHTTP(qRec, qReq)
	if qRec.Code != http.StatusOK {
		t.Fatalf("POST /v1/fx/quote status = %d, body = %s", qRec.Code, qRec.Body.String())
	}
	var resp struct {
		SourceAmount   int64  `json:"source_amount"`
		TargetAmount   int64  `json:"target_amount"`
		TargetCurrency string `json:"target_currency"`
		FXRate         string `json:"fx_rate"`
	}
	if err := json.Unmarshal(qRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal quote: %v", err)
	}
	if resp.TargetAmount != 9200 || resp.TargetCurrency != "EUR" || resp.FXRate != "0.920000" {
		t.Fatalf("unexpected quote response: %+v", resp)
	}
}

// TestSaga_CrossCurrencyCompensationAndIdempotency verifies:
//  1. Cross-currency idempotency replay preserves the originally locked FX rate & target amount
//     even when the live FX rate subsequently changes.
//  2. When CaptureFX returns a RejectionError (e.g. target wallet currency mismatch),
//     the saga compensates by releasing the source hold and transitions to reversed.
func TestSaga_CrossCurrencyCompensationAndIdempotency(t *testing.T) {
	pool, _ := testutil.StartPostgres(t, "transfer")
	store := transfer.NewStore(pool)
	ctx := context.Background()

	provider := fx.NewStaticProvider()
	h := transfer.NewHandler(store, nil)
	h.SetFXProvider(provider)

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

	// 1. Create cross-currency transfer at 0.920000 (10000 USD -> 9200 EUR).
	payload, _ := json.Marshal(map[string]any{
		"from_wallet_id":  fromID.String(),
		"to_wallet_id":    toID.String(),
		"amount":          10000,
		"currency":        "USD",
		"target_currency": "EUR",
	})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/transfers", bytes.NewReader(payload))
	req1.Header.Set("Authorization", "Bearer "+token)
	req1.Header.Set("Idempotency-Key", "fx-idem-1")
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("POST /v1/transfers status = %d, body = %s", rec1.Code, rec1.Body.String())
	}

	var first struct {
		ID           uuid.UUID `json:"id"`
		TargetAmount int64     `json:"target_amount"`
		FXRate       string    `json:"fx_rate"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &first)
	if first.TargetAmount != 9200 || first.FXRate != "0.920000" {
		t.Fatalf("first transfer FX = %+v, want 9200 / 0.920000", first)
	}

	// Change live FX rate to 0.950000, then replay with the same Idempotency-Key.
	if err := provider.SetRate("USD", "EUR", 950_000); err != nil {
		t.Fatalf("SetRate: %v", err)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/v1/transfers", bytes.NewReader(payload))
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.Header.Set("Idempotency-Key", "fx-idem-1")
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusAccepted || rec2.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("expected 202 + Idempotent-Replayed=true, got %d", rec2.Code)
	}

	var replayed struct {
		ID           uuid.UUID `json:"id"`
		TargetAmount int64     `json:"target_amount"`
		FXRate       string    `json:"fx_rate"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &replayed)
	if replayed.ID != first.ID || replayed.TargetAmount != 9200 || replayed.FXRate != "0.920000" {
		t.Fatalf("replayed transfer did not preserve locked FX rate: %+v", replayed)
	}

	// 2. Drive saga with a failing CaptureFX -> must compensate (Release) and reach reversed.
	recWallet := &recordingWalletClient{
		captureErr: &transfer.RejectionError{Code: "currency_mismatch", Message: "receiver wallet currency mismatch"},
	}
	logger := logging.New(logging.Options{Service: "transfer-test", Level: -4, Out: io.Discard})
	orch := transfer.NewOrchestrator(store, recWallet, logger)

	// Step 1: pending -> funds_held (Hold)
	orch.RunOnce(ctx)
	// Step 2: funds_held -> compensating (CaptureFX rejected)
	orch.RunOnce(ctx)
	// Step 3: compensating -> reversed (Release)
	orch.RunOnce(ctx)

	final, err := store.GetByID(ctx, userID, first.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if final.State != string(transfer.StateReversed) {
		t.Fatalf("final state = %q, want %q", final.State, transfer.StateReversed)
	}
	if !recWallet.held || !recWallet.captureFX || !recWallet.released {
		t.Fatalf("expected held, captureFX, and released to all be true: %+v", recWallet)
	}
}

func generateTestEd25519Keys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 keypair: %v", err)
	}
	return pub, priv
}

func issueTestToken(t *testing.T, priv ed25519.PrivateKey, userID uuid.UUID) string {
	t.Helper()
	now := time.Now().UTC()
	claims := jwt.RegisteredClaims{
		Issuer:    "payments-auth",
		Audience:  jwt.ClaimStrings{"payments-api"},
		Subject:   userID.String(),
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	signed, err := tok.SignedString(priv)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	return signed
}
