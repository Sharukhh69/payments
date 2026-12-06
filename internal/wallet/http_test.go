package wallet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/wallet"
)

func setupTestHTTP(t *testing.T) (http.Handler, *wallet.Store) {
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

	store := wallet.NewStore(pool)
	svc := wallet.NewService(store)
	idemStore := idempotency.NewStore(pool, nil)

	mux := http.NewServeMux()
	wallet.NewHandler(svc, idemStore).RegisterRoutes(mux)
	mux.HandleFunc("/", httpx.NotFound)

	logger := logging.New(logging.Options{
		Service: "wallet-test",
		Level:   slog.LevelError,
		Format:  "json",
		Out:     io.Discard,
	})

	handler := httpx.Chain(mux, httpx.RequestID, httpx.AccessLog(logger), httpx.Recover(logger))
	return handler, store
}

func doJSON(t *testing.T, h http.Handler, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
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

func TestWalletHTTPCreateAndDuplicate(t *testing.T) {
	h, store := setupTestHTTP(t)
	ownerID := uuid.New()

	rec := doJSON(t, h, http.MethodPost, "/v1/wallets", `{"owner_id":"`+ownerID.String()+`","currency":"USD"}`)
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
	if _, ok := created["kind"]; ok {
		t.Errorf("internal field 'kind' exposed in response: %+v", created)
	}
	if _, ok := created["normal_balance"]; ok {
		t.Errorf("internal field 'normal_balance' exposed in response: %+v", created)
	}
	if gotLoc := rec.Header().Get("Location"); gotLoc != "/v1/wallets/"+walletID {
		t.Errorf("Location = %q, want /v1/wallets/%s", gotLoc, walletID)
	}

	// GET /v1/wallets/{id}
	getRec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+walletID, "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("get status = %d, want 200: %s", getRec.Code, getRec.Body.String())
	}

	// Duplicate wallet -> 409 Conflict
	dupRec := doJSON(t, h, http.MethodPost, "/v1/wallets", `{"owner_id":"`+ownerID.String()+`","currency":"USD"}`)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d, want 409: %s", dupRec.Code, dupRec.Body.String())
	}

	// System settlement account must be hidden as 404
	settlement, err := store.SystemAccount(context.Background(), "settlement", "USD")
	if err != nil {
		t.Fatalf("SystemAccount: %v", err)
	}
	sysRec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+settlement.ID.String(), "")
	if sysRec.Code != http.StatusNotFound {
		t.Fatalf("system account get status = %d, want 404: %s", sysRec.Code, sysRec.Body.String())
	}
}

func TestWalletHTTPDepositsAndRejections(t *testing.T) {
	h, _ := setupTestHTTP(t)
	ownerID := uuid.New()

	createRec := doJSON(t, h, http.MethodPost, "/v1/wallets", `{"owner_id":"`+ownerID.String()+`","currency":"USD"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	// Valid deposit -> 201
	depRec := doJSON(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", `{"amount":2500,"currency":"USD"}`)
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
			rec := doJSON(t, h, http.MethodPost, tc.target, tc.body)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}

	balRec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+created.ID+"/balance", "")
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
	h, _ := setupTestHTTP(t)
	ownerID := uuid.New()

	createRec := doJSON(t, h, http.MethodPost, "/v1/wallets", `{"owner_id":"`+ownerID.String()+`","currency":"EUR"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	for _, amt := range []string{"100", "200", "300"} {
		rec := doJSON(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", `{"amount":`+amt+`,"currency":"EUR"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("deposit(%s) status = %d: %s", amt, rec.Code, rec.Body.String())
		}
	}

	// Page 1: limit=2 -> [300, 200] + next_cursor
	page1Rec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+created.ID+"/entries?limit=2", "")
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
	page2Rec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+created.ID+"/entries?limit=2&cursor="+page1.NextCursor, "")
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
	badLimitRec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+created.ID+"/entries?limit=abc", "")
	if badLimitRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad limit status = %d, want 422: %s", badLimitRec.Code, badLimitRec.Body.String())
	}
}

func TestWalletHTTPTransfers(t *testing.T) {
	h, _ := setupTestHTTP(t)

	createWallet := func(currency string) string {
		rec := doJSON(t, h, http.MethodPost, "/v1/wallets", `{"owner_id":"`+uuid.NewString()+`","currency":"`+currency+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create wallet: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.ID
	}

	fromID := createWallet("USD")
	toID := createWallet("USD")
	eurID := createWallet("EUR")

	if rec := doJSON(t, h, http.MethodPost, "/v1/wallets/"+fromID+"/deposits", `{"amount":1000,"currency":"USD"}`); rec.Code != http.StatusCreated {
		t.Fatalf("seed deposit: %d %s", rec.Code, rec.Body.String())
	}

	// Happy path transfer -> 201
	rec := doJSON(t, h, http.MethodPost, "/v1/transfers", `{"from_wallet_id":"`+fromID+`","to_wallet_id":"`+toID+`","amount":400,"currency":"USD"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("transfer status = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var trResp struct {
		TransactionID string `json:"transaction_id"`
		FromWalletID  string `json:"from_wallet_id"`
		ToWalletID    string `json:"to_wallet_id"`
		Amount        int64  `json:"amount"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &trResp)
	if trResp.TransactionID == "" || trResp.FromWalletID != fromID || trResp.ToWalletID != toID || trResp.Amount != 400 {
		t.Fatalf("unexpected transfer response: %+v", trResp)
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
			r := doJSON(t, h, http.MethodPost, "/v1/transfers", tc.body)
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
	h, _ := setupTestHTTP(t)

	createWallet := func() string {
		rec := doJSON(t, h, http.MethodPost, "/v1/wallets", `{"owner_id":"`+uuid.NewString()+`","currency":"USD"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create wallet: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.ID
	}

	fromID := createWallet()
	toID := createWallet()

	if rec := doJSON(t, h, http.MethodPost, "/v1/wallets/"+fromID+"/deposits", `{"amount":10000,"currency":"USD"}`); rec.Code != http.StatusCreated {
		t.Fatalf("seed deposit: %d %s", rec.Code, rec.Body.String())
	}

	idemKey := "storm-" + uuid.NewString()
	body := `{"from_wallet_id":"` + fromID + `","to_wallet_id":"` + toID + `","amount":2500,"currency":"USD"}`

	var createdFresh, replayed, inProgress, unexpected int32
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}

	concurrently(20, func(_ int) {
		rec := doJSON(t, h, http.MethodPost, "/v1/transfers", body, "Idempotency-Key", idemKey)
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

	// Verify money moved exactly once: fromID = 7500, toID = 2500.
	fromBalRec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+fromID+"/balance", "")
	var fromBal struct {
		Balance int64 `json:"balance"`
	}
	_ = json.Unmarshal(fromBalRec.Body.Bytes(), &fromBal)
	if fromBal.Balance != 7500 {
		t.Fatalf("from balance = %d, want 7500", fromBal.Balance)
	}

	toBalRec := doJSON(t, h, http.MethodGet, "/v1/wallets/"+toID+"/balance", "")
	var toBal struct {
		Balance int64 `json:"balance"`
	}
	_ = json.Unmarshal(toBalRec.Body.Bytes(), &toBal)
	if toBal.Balance != 2500 {
		t.Fatalf("to balance = %d, want 2500", toBal.Balance)
	}
}
