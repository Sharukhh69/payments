package wallet_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/wallet"
)

type testAuthEnv struct {
	handler http.Handler
	store   *wallet.Store
	issuer  *auth.TokenIssuer
}

func (e *testAuthEnv) tokenFor(t *testing.T, userID uuid.UUID) string {
	t.Helper()
	tok, err := e.issuer.IssueAccessToken(userID)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	return tok
}

func setupTestHTTP(t *testing.T) *testAuthEnv {
	t.Helper()

	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WALLET_TEST_DATABASE_URL not set")
	}

	ctx := context.Background()
	pool, err := postgres.NewPool(ctx, dsn, 10)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	verifier, err := authn.NewVerifier(pub)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	issuer, err := auth.NewTokenIssuer(priv, 15*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenIssuer: %v", err)
	}

	store := wallet.NewStore(pool)
	svc := wallet.NewService(store)
	idemStore := idempotency.NewStore(pool, nil)

	mux := http.NewServeMux()
	wallet.NewHandler(svc, idemStore).RegisterRoutes(mux, verifier)
	mux.HandleFunc("/", httpx.NotFound)

	logger := logging.New(logging.Options{
		Service: "wallet-test",
		Level:   slog.LevelError,
		Format:  "json",
		Out:     io.Discard,
	})

	handler := httpx.Chain(mux, httpx.RequestID, httpx.AccessLog(logger), httpx.Recover(logger))
	return &testAuthEnv{handler: handler, store: store, issuer: issuer}
}

func doJSONAuth(t *testing.T, h http.Handler, token, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPost && (strings.HasSuffix(target, "/deposits") || target == "/v1/transfers") {
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			req.Header.Del(headers[i])
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestWalletHTTPCreateDuplicateAndOwnership(t *testing.T) {
	env := setupTestHTTP(t)
	aliceID := uuid.New()
	bobID := uuid.New()
	aliceTok := env.tokenFor(t, aliceID)
	bobTok := env.tokenFor(t, bobID)

	// Unauthenticated -> 401
	unauthRec := doJSONAuth(t, env.handler, "", http.MethodPost, "/v1/wallets", `{"currency":"USD"}`)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", unauthRec.Code)
	}

	// Create wallet for Alice -> 201
	rec := doJSONAuth(t, env.handler, aliceTok, http.MethodPost, "/v1/wallets", `{"currency":"USD"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201: %s", rec.Code, rec.Body.String())
	}

	var created map[string]any
	if err := json.NewDecoder(bytes.NewReader(rec.Body.Bytes())).Decode(&created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	walletID, _ := created["id"].(string)
	if walletID == "" {
		t.Fatalf("missing id in response: %+v", created)
	}
	if created["owner_id"] != aliceID.String() {
		t.Errorf("owner_id = %v, want %s", created["owner_id"], aliceID)
	}
	if _, ok := created["kind"]; ok {
		t.Errorf("internal field 'kind' exposed in response: %+v", created)
	}
	if _, ok := created["normal_balance"]; ok {
		t.Errorf("internal field 'normal_balance' exposed in response: %+v", created)
	}
	if gotLoc := rec.Header().Get("Location"); gotLoc != "/v1/wallets/"+walletID {
		t.Errorf("Location = %q, want /v1/wallets/%s", gotLoc, walletID)
	}

	// Alice can GET her own wallet -> 200
	getRec := doJSONAuth(t, env.handler, aliceTok, http.MethodGet, "/v1/wallets/"+walletID, "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("get status = %d, want 200: %s", getRec.Code, getRec.Body.String())
	}

	// Bob cannot view, check balance, list entries, or deposit into Alice's wallet -> 404
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/wallets/" + walletID, ""},
		{http.MethodGet, "/v1/wallets/" + walletID + "/balance", ""},
		{http.MethodGet, "/v1/wallets/" + walletID + "/entries", ""},
		{http.MethodPost, "/v1/wallets/" + walletID + "/deposits", `{"amount":100,"currency":"USD"}`},
	} {
		r := doJSONAuth(t, env.handler, bobTok, tc.method, tc.path, tc.body)
		if r.Code != http.StatusNotFound {
			t.Fatalf("bob %s %s status = %d, want 404: %s", tc.method, tc.path, r.Code, r.Body.String())
		}
	}

	// Duplicate wallet for Alice -> 409 Conflict
	dupRec := doJSONAuth(t, env.handler, aliceTok, http.MethodPost, "/v1/wallets", `{"currency":"USD"}`)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d, want 409: %s", dupRec.Code, dupRec.Body.String())
	}

	// System settlement account must be hidden as 404
	settlement, err := env.store.SystemAccount(context.Background(), "settlement", "USD")
	if err != nil {
		t.Fatalf("SystemAccount: %v", err)
	}
	sysRec := doJSONAuth(t, env.handler, aliceTok, http.MethodGet, "/v1/wallets/"+settlement.ID.String(), "")
	if sysRec.Code != http.StatusNotFound {
		t.Fatalf("system account get status = %d, want 404: %s", sysRec.Code, sysRec.Body.String())
	}
}

func TestWalletHTTPDepositsAndRejections(t *testing.T) {
	env := setupTestHTTP(t)
	tok := env.tokenFor(t, uuid.New())

	createRec := doJSONAuth(t, env.handler, tok, http.MethodPost, "/v1/wallets", `{"currency":"USD"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	// Valid deposit -> 201
	depRec := doJSONAuth(t, env.handler, tok, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", `{"amount":2500,"currency":"USD"}`)
	if depRec.Code != http.StatusCreated {
		t.Fatalf("deposit status = %d, want 201: %s", depRec.Code, depRec.Body.String())
	}

	// Rejection cases must leave balance unchanged at 2500
	cases := []struct {
		name       string
		target     string
		body       string
		wantStatus int
	}{
		{
			name:       "unknown field returns 400",
			target:     "/v1/wallets/" + created.ID + "/deposits",
			body:       `{"amount":100,"currency":"USD","extra":"nope"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "zero amount returns 422",
			target:     "/v1/wallets/" + created.ID + "/deposits",
			body:       `{"amount":0,"currency":"USD"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "over max amount returns 422",
			target:     "/v1/wallets/" + created.ID + "/deposits",
			body:       `{"amount":100000001,"currency":"USD"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "currency mismatch returns 422",
			target:     "/v1/wallets/" + created.ID + "/deposits",
			body:       `{"amount":100,"currency":"EUR"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "missing wallet returns 404",
			target:     "/v1/wallets/" + uuid.NewString() + "/deposits",
			body:       `{"amount":100,"currency":"USD"}`,
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSONAuth(t, env.handler, tok, http.MethodPost, tc.target, tc.body)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}

	balRec := doJSONAuth(t, env.handler, tok, http.MethodGet, "/v1/wallets/"+created.ID+"/balance", "")
	if balRec.Code != http.StatusOK {
		t.Fatalf("balance status = %d, want 200: %s", balRec.Code, balRec.Body.String())
	}
	var bal struct {
		Balance int64 `json:"balance"`
	}
	_ = json.Unmarshal(balRec.Body.Bytes(), &bal)
	if bal.Balance != 2500 {
		t.Fatalf("balance = %d, want 2500 (rejections must not mutate balance)", bal.Balance)
	}
}

func TestWalletHTTPEntriesPagination(t *testing.T) {
	env := setupTestHTTP(t)
	tok := env.tokenFor(t, uuid.New())

	createRec := doJSONAuth(t, env.handler, tok, http.MethodPost, "/v1/wallets", `{"currency":"EUR"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	for _, amt := range []string{"100", "200", "300"} {
		rec := doJSONAuth(t, env.handler, tok, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", `{"amount":`+amt+`,"currency":"EUR"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("deposit(%s) status = %d: %s", amt, rec.Code, rec.Body.String())
		}
	}

	// Page 1: limit=2 -> [300, 200] + next_cursor
	page1Rec := doJSONAuth(t, env.handler, tok, http.MethodGet, "/v1/wallets/"+created.ID+"/entries?limit=2", "")
	if page1Rec.Code != http.StatusOK {
		t.Fatalf("page1 status = %d: %s", page1Rec.Code, page1Rec.Body.String())
	}
	var page1 struct {
		Entries []struct {
			ID     int64 `json:"id"`
			Amount int64 `json:"amount"`
		} `json:"entries"`
		NextCursor string `json:"next_cursor"`
	}
	_ = json.Unmarshal(page1Rec.Body.Bytes(), &page1)
	if len(page1.Entries) != 2 || page1.Entries[0].Amount != 300 || page1.Entries[1].Amount != 200 {
		t.Fatalf("unexpected page1 entries: %+v", page1.Entries)
	}
	if page1.NextCursor == "" {
		t.Fatal("expected non-empty next_cursor on page 1")
	}

	// Page 2: cursor -> [100], empty next_cursor
	page2Rec := doJSONAuth(t, env.handler, tok, http.MethodGet, "/v1/wallets/"+created.ID+"/entries?limit=2&cursor="+page1.NextCursor, "")
	if page2Rec.Code != http.StatusOK {
		t.Fatalf("page2 status = %d: %s", page2Rec.Code, page2Rec.Body.String())
	}
	var page2 struct {
		Entries []struct {
			ID     int64 `json:"id"`
			Amount int64 `json:"amount"`
		} `json:"entries"`
		NextCursor string `json:"next_cursor"`
	}
	_ = json.Unmarshal(page2Rec.Body.Bytes(), &page2)
	if len(page2.Entries) != 1 || page2.Entries[0].Amount != 100 {
		t.Fatalf("unexpected page2 entries: %+v", page2.Entries)
	}
	if page2.NextCursor != "" {
		t.Fatalf("expected empty next_cursor on last page, got %q", page2.NextCursor)
	}

	// Non-integer limit -> 422
	badLimitRec := doJSONAuth(t, env.handler, tok, http.MethodGet, "/v1/wallets/"+created.ID+"/entries?limit=abc", "")
	if badLimitRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad limit status = %d, want 422: %s", badLimitRec.Code, badLimitRec.Body.String())
	}
}

func TestWalletHTTPTransfers(t *testing.T) {
	env := setupTestHTTP(t)
	aliceTok := env.tokenFor(t, uuid.New())
	bobTok := env.tokenFor(t, uuid.New())

	createWallet := func(tok, currency string) string {
		rec := doJSONAuth(t, env.handler, tok, http.MethodPost, "/v1/wallets", `{"currency":"`+currency+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create wallet: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.ID
	}

	fromID := createWallet(aliceTok, "USD")
	toID := createWallet(bobTok, "USD")
	eurID := createWallet(bobTok, "EUR")

	if rec := doJSONAuth(t, env.handler, aliceTok, http.MethodPost, "/v1/wallets/"+fromID+"/deposits", `{"amount":1000,"currency":"USD"}`); rec.Code != http.StatusCreated {
		t.Fatalf("seed deposit: %d %s", rec.Code, rec.Body.String())
	}

	// Alice can transfer from her wallet to Bob's wallet -> 201
	rec := doJSONAuth(t, env.handler, aliceTok, http.MethodPost, "/v1/transfers", `{"from_wallet_id":"`+fromID+`","to_wallet_id":"`+toID+`","amount":400,"currency":"USD"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("transfer status = %d, want 201: %s", rec.Code, rec.Body.String())
	}

	// Bob cannot debit Alice's wallet -> 404
	stealRec := doJSONAuth(t, env.handler, bobTok, http.MethodPost, "/v1/transfers", `{"from_wallet_id":"`+fromID+`","to_wallet_id":"`+toID+`","amount":100,"currency":"USD"}`)
	if stealRec.Code != http.StatusNotFound {
		t.Fatalf("bob debit alice status = %d, want 404: %s", stealRec.Code, stealRec.Body.String())
	}

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "insufficient funds returns 422 insufficient_funds",
			body:       `{"from_wallet_id":"` + fromID + `","to_wallet_id":"` + toID + `","amount":700,"currency":"USD"}`,
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "insufficient_funds",
		},
		{
			name:       "same wallet returns 422",
			body:       `{"from_wallet_id":"` + fromID + `","to_wallet_id":"` + fromID + `","amount":100,"currency":"USD"}`,
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "validation_error",
		},
		{
			name:       "currency mismatch returns 422",
			body:       `{"from_wallet_id":"` + fromID + `","to_wallet_id":"` + eurID + `","amount":100,"currency":"USD"}`,
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "validation_error",
		},
		{
			name:       "missing wallet returns 404",
			body:       `{"from_wallet_id":"` + fromID + `","to_wallet_id":"` + uuid.NewString() + `","amount":100,"currency":"USD"}`,
			wantStatus: http.StatusNotFound,
			wantCode:   "not_found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := doJSONAuth(t, env.handler, aliceTok, http.MethodPost, "/v1/transfers", tc.body)
			if r.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", r.Code, tc.wantStatus, r.Body.String())
			}
			var errEnv struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(r.Body.Bytes(), &errEnv)
			if errEnv.Error.Code != tc.wantCode {
				t.Errorf("error code = %q, want %q", errEnv.Error.Code, tc.wantCode)
			}
		})
	}
}

func TestTransferRetryStorm(t *testing.T) {
	env := setupTestHTTP(t)
	aliceTok := env.tokenFor(t, uuid.New())
	bobTok := env.tokenFor(t, uuid.New())

	createWallet := func(tok string) string {
		rec := doJSONAuth(t, env.handler, tok, http.MethodPost, "/v1/wallets", `{"currency":"USD"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create wallet: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.ID
	}

	fromID := createWallet(aliceTok)
	toID := createWallet(bobTok)

	if rec := doJSONAuth(t, env.handler, aliceTok, http.MethodPost, "/v1/wallets/"+fromID+"/deposits", `{"amount":10000,"currency":"USD"}`); rec.Code != http.StatusCreated {
		t.Fatalf("seed deposit: %d %s", rec.Code, rec.Body.String())
	}

	idemKey := "storm-" + uuid.NewString()
	body := `{"from_wallet_id":"` + fromID + `","to_wallet_id":"` + toID + `","amount":2500,"currency":"USD"}`

	var createdFresh, replayed, inProgress, unexpected int32
	mu := make(chan struct{}, 1)
	mu <- struct{}{}

	concurrently(20, func(_ int) {
		rec := doJSONAuth(t, env.handler, aliceTok, http.MethodPost, "/v1/transfers", body, "Idempotency-Key", idemKey)
		<-mu
		switch {
		case rec.Code == http.StatusCreated && rec.Header().Get("Idempotent-Replayed") == "":
			createdFresh++
		case rec.Code == http.StatusCreated && rec.Header().Get("Idempotent-Replayed") == "true":
			replayed++
		case rec.Code == http.StatusConflict:
			inProgress++
		default:
			unexpected++
			t.Errorf("unexpected response: status=%d replayed=%q body=%s", rec.Code, rec.Header().Get("Idempotent-Replayed"), rec.Body.String())
		}
		mu <- struct{}{}
	})

	if createdFresh != 1 {
		t.Fatalf("createdFresh = %d, want 1 (replayed=%d, inProgress=%d, unexpected=%d)", createdFresh, replayed, inProgress, unexpected)
	}
	if createdFresh+replayed+inProgress != 20 {
		t.Fatalf("total responses = %d, want 20", createdFresh+replayed+inProgress)
	}

	fromBalRec := doJSONAuth(t, env.handler, aliceTok, http.MethodGet, "/v1/wallets/"+fromID+"/balance", "")
	var fromBal struct {
		Balance int64 `json:"balance"`
	}
	_ = json.Unmarshal(fromBalRec.Body.Bytes(), &fromBal)
	if fromBal.Balance != 7500 {
		t.Fatalf("from balance = %d, want 7500", fromBal.Balance)
	}

	toBalRec := doJSONAuth(t, env.handler, bobTok, http.MethodGet, "/v1/wallets/"+toID+"/balance", "")
	var toBal struct {
		Balance int64 `json:"balance"`
	}
	_ = json.Unmarshal(toBalRec.Body.Bytes(), &toBal)
	if toBal.Balance != 2500 {
		t.Fatalf("to balance = %d, want 2500", toBal.Balance)
	}
}
