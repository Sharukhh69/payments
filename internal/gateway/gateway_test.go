package gateway_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/gateway"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/wallet"
	"github.com/sharukhh69/payment/internal/wallet/walletclient"
)

func setupGatewayEnv(t *testing.T, authHandler http.Handler) (http.Handler, *auth.TokenIssuer) {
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

	logger := logging.New(logging.Options{
		Service: "gateway-test",
		Level:   slog.LevelError,
		Format:  "json",
		Out:     io.Discard,
	})

	store := wallet.NewStore(pool)
	svc := wallet.NewService(store)
	idemStore := idempotency.NewStore(pool, nil)

	lis := bufconn.Listen(1024 * 1024)
	grpcSrv := grpcx.NewServer(logger, authn.UnaryInterceptor(verifier))
	walletv1.RegisterWalletServiceServer(grpcSrv, wallet.NewGRPCServer(svc, idemStore))
	go func() { _ = grpcSrv.Serve(lis) }()
	t.Cleanup(func() {
		grpcSrv.Stop()
		_ = lis.Close()
	})

	walletClient, err := walletclient.New(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("walletclient.New: %v", err)
	}
	t.Cleanup(func() { _ = walletClient.Close() })

	if authHandler == nil {
		authHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	}
	authSrv := httptest.NewServer(authHandler)
	t.Cleanup(authSrv.Close)
	authURL, _ := url.Parse(authSrv.URL)

	gw := gateway.New(gateway.Options{
		Logger:      logger,
		Verifier:    verifier,
		AuthURL:     authURL,
		Wallet:      walletClient,
		IPLimiter:   gateway.NewLimiter(nil, "rl:ip", 20, time.Minute),
		UserLimiter: gateway.NewLimiter(nil, "rl:user", 120, time.Minute),
		CORSOrigins: []string{"http://localhost:3000"},
	})

	return gw, issuer
}

func TestGatewayCORSAndAuthProxy(t *testing.T) {
	var seenXFF, seenReqID string
	authMock := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenXFF = r.Header.Get("X-Forwarded-For")
		seenReqID = r.Header.Get("X-Request-Id")
		w.Header().Set("X-Request-Id", "upstream-dup")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	gw, issuer := setupGatewayEnv(t, authMock)

	// 1. CORS preflight (no auth required)
	preReq := httptest.NewRequest(http.MethodOptions, "/v1/wallets", nil)
	preReq.Header.Set("Origin", "http://localhost:3000")
	preRec := httptest.NewRecorder()
	gw.ServeHTTP(preRec, preReq)
	if preRec.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", preRec.Code)
	}
	if preRec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Errorf("ACAO = %q, want http://localhost:3000", preRec.Header().Get("Access-Control-Allow-Origin"))
	}

	// 2. Auth proxy strips forged X-Forwarded-For and deduplicates X-Request-Id
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(`{"email":"a@b.com","password":"x"}`))
	req.RemoteAddr = "198.51.100.2:4444"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("X-Request-Id", "gw-req-123")
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy login status = %d, want 200", rec.Code)
	}
	if seenXFF != "198.51.100.2" {
		t.Errorf("upstream X-Forwarded-For = %q, want 198.51.100.2", seenXFF)
	}
	if seenReqID != "gw-req-123" {
		t.Errorf("upstream X-Request-Id = %q, want gw-req-123", seenReqID)
	}
	if got := rec.Header().Values("X-Request-Id"); len(got) != 1 || got[0] != "gw-req-123" {
		t.Errorf("response X-Request-Id values = %v, want [gw-req-123]", got)
	}

	// 3. Private auth route /v1/auth/me requires JWT
	meUnauth := httptest.NewRecorder()
	gw.ServeHTTP(meUnauth, httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil))
	if meUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth /v1/auth/me status = %d, want 401", meUnauth.Code)
	}

	tok, _ := issuer.IssueAccessToken(uuid.New())
	meAuthReq := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	meAuthReq.Header.Set("Authorization", "Bearer "+tok)
	meAuthRec := httptest.NewRecorder()
	gw.ServeHTTP(meAuthRec, meAuthReq)
	if meAuthRec.Code != http.StatusOK {
		t.Fatalf("auth /v1/auth/me status = %d, want 200", meAuthRec.Code)
	}
}

func TestGatewayWalletGRPCTranslationAndOwnership(t *testing.T) {
	gw, issuer := setupGatewayEnv(t, nil)

	aliceTok, _ := issuer.IssueAccessToken(uuid.New())
	bobTok, _ := issuer.IssueAccessToken(uuid.New())

	do := func(tok, method, path, body, idemKey string) *httptest.ResponseRecorder {
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, r)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		return rec
	}

	// Create wallets for Alice and Bob
	aliceCreate := do(aliceTok, http.MethodPost, "/v1/wallets", `{"currency":"USD"}`, "")
	if aliceCreate.Code != http.StatusCreated {
		t.Fatalf("create alice wallet = %d: %s", aliceCreate.Code, aliceCreate.Body.String())
	}
	var aliceW struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(aliceCreate.Body.Bytes(), &aliceW)

	bobCreate := do(bobTok, http.MethodPost, "/v1/wallets", `{"currency":"USD"}`, "")
	if bobCreate.Code != http.StatusCreated {
		t.Fatalf("create bob wallet = %d: %s", bobCreate.Code, bobCreate.Body.String())
	}
	var bobW struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(bobCreate.Body.Bytes(), &bobW)

	// Deposit to Alice's wallet + replay
	depKey := "gw-dep-" + uuid.NewString()
	dep1 := do(aliceTok, http.MethodPost, "/v1/wallets/"+aliceW.ID+"/deposits", `{"amount":5000,"currency":"USD"}`, depKey)
	if dep1.Code != http.StatusCreated {
		t.Fatalf("deposit(1) = %d: %s", dep1.Code, dep1.Body.String())
	}
	dep2 := do(aliceTok, http.MethodPost, "/v1/wallets/"+aliceW.ID+"/deposits", `{"amount":5000,"currency":"USD"}`, depKey)
	if dep2.Code != http.StatusCreated || dep2.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("deposit(2) = %d replayed=%q: %s", dep2.Code, dep2.Header().Get("Idempotent-Replayed"), dep2.Body.String())
	}

	// Transfer from Alice to Bob
	trRec := do(aliceTok, http.MethodPost, "/v1/transfers", `{"from_wallet_id":"`+aliceW.ID+`","to_wallet_id":"`+bobW.ID+`","amount":1200,"currency":"USD"}`, "gw-tr-"+uuid.NewString())
	if trRec.Code != http.StatusCreated {
		t.Fatalf("transfer = %d: %s", trRec.Code, trRec.Body.String())
	}

	// Alice balance = 3800
	balRec := do(aliceTok, http.MethodGet, "/v1/wallets/"+aliceW.ID+"/balance", "", "")
	if balRec.Code != http.StatusOK {
		t.Fatalf("balance = %d: %s", balRec.Code, balRec.Body.String())
	}
	var bal struct {
		Balance int64 `json:"balance"`
	}
	_ = json.Unmarshal(balRec.Body.Bytes(), &bal)
	if bal.Balance != 3800 {
		t.Fatalf("alice balance = %d, want 3800", bal.Balance)
	}

	// Bob cannot view Alice's wallet -> 404
	bobGetAlice := do(bobTok, http.MethodGet, "/v1/wallets/"+aliceW.ID, "", "")
	if bobGetAlice.Code != http.StatusNotFound {
		t.Fatalf("bob get alice wallet = %d, want 404", bobGetAlice.Code)
	}
}
