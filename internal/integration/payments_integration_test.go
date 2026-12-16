package integration_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	authv1 "github.com/sharukhh69/payment/gen/auth/v1"
	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/gateway"
	"github.com/sharukhh69/payment/internal/notification"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/natsx"
	"github.com/sharukhh69/payment/internal/platform/outbox"
	"github.com/sharukhh69/payment/internal/platform/testutil"
	"github.com/sharukhh69/payment/internal/wallet"
	"github.com/sharukhh69/payment/internal/wallet/walletclient"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

func discardLogger() *slog.Logger {
	return logging.New(logging.Options{Service: "integration-test", Level: slog.LevelError, Out: io.Discard})
}

func generateTestKeys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 keypair: %v", err)
	}
	return pub, priv
}

// TestIntegration_LedgerConcurrencyAndConservation verifies deterministic lock
// ordering prevents deadlocks under bidirectional concurrent transfers,
// prevents overdraws, and preserves zero-sum double-entry invariants.
func TestIntegration_LedgerConcurrencyAndConservation(t *testing.T) {
	pool, _ := testutil.StartPostgres(t, "wallet")
	ctx := context.Background()
	svc := wallet.NewService(wallet.NewStore(pool))

	wA, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(A): %v", err)
	}
	wB, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(B): %v", err)
	}

	const initialEach = int64(500_00)
	if _, err := svc.Deposit(ctx, wA.ID, wallet.Money{Amount: initialEach, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit(A): %v", err)
	}
	if _, err := svc.Deposit(ctx, wB.ID, wallet.Money{Amount: initialEach, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit(B): %v", err)
	}

	// Bidirectional concurrent transfers between the exact same two wallets.
	const workers = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	var unexpectedErrs atomic.Int32
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			<-start
			from, to := wA.ID.String(), wB.ID.String()
			if idx%2 == 1 {
				from, to = to, from
			}
			_, err := svc.Transfer(ctx, from, to, wallet.Money{Amount: 25_00, Currency: "USD"})
			if err != nil && !errors.Is(err, wallet.ErrInsufficientFunds) {
				unexpectedErrs.Add(1)
				t.Errorf("unexpected transfer error: %v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if unexpectedErrs.Load() != 0 {
		t.Fatalf("unexpectedErrs = %d, want 0", unexpectedErrs.Load())
	}

	balA, err := svc.Balance(ctx, wA.ID)
	if err != nil {
		t.Fatalf("Balance(A): %v", err)
	}
	balB, err := svc.Balance(ctx, wB.ID)
	if err != nil {
		t.Fatalf("Balance(B): %v", err)
	}
	if balA.Balance < 0 || balB.Balance < 0 {
		t.Fatalf("negative balance detected: A=%d B=%d", balA.Balance, balB.Balance)
	}
	if balA.Balance+balB.Balance != 2*initialEach {
		t.Fatalf("conservation violated: A(%d) + B(%d) = %d, want %d",
			balA.Balance, balB.Balance, balA.Balance+balB.Balance, 2*initialEach)
	}

	// Verify double-entry sum across the entire entries table is zero.
	var ledgerNet int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(CASE WHEN direction = 'debit' THEN amount ELSE -amount END), 0)
		FROM entries
	`).Scan(&ledgerNet); err != nil {
		t.Fatalf("query ledger net: %v", err)
	}
	if ledgerNet != 0 {
		t.Fatalf("ledger net = %d, want 0", ledgerNet)
	}
}

// TestIntegration_IdempotencyReplayAndInFlightProtection verifies that
// concurrent duplicate requests with the same Idempotency-Key execute once,
// replay cleanly via Postgres + Redis, and reject mismatched payloads with 422.
func TestIntegration_IdempotencyReplayAndInFlightProtection(t *testing.T) {
	pool, _ := testutil.StartPostgres(t, "wallet")
	rdb, _ := testutil.StartRedis(t)
	ctx := context.Background()

	pub, priv := generateTestKeys(t)
	issuer, err := auth.NewTokenIssuer(priv, 15*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenIssuer: %v", err)
	}
	verifier, err := authn.NewVerifier(pub)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	svc := wallet.NewService(wallet.NewStore(pool))
	idem := idempotency.NewStore(pool, rdb)
	handler := wallet.NewHandler(svc, idem)

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux, verifier)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ownerID := uuid.New()
	tok, err := issuer.IssueAccessToken(ownerID)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}

	wFrom, err := svc.CreateWallet(ctx, ownerID.String(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(from): %v", err)
	}
	wTo, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(to): %v", err)
	}
	if _, err := svc.Deposit(ctx, wFrom.ID, wallet.Money{Amount: 100_00, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit: %v", err)
	}

	idemKey := "idem-" + uuid.NewString()
	reqBody := fmt.Sprintf(`{"from_wallet_id":%q,"to_wallet_id":%q,"amount":2500,"currency":"USD"}`, wFrom.ID, wTo.ID)

	const concurrentReqs = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var createdCount atomic.Int32
	var conflictCount atomic.Int32
	var badStatus atomic.Int32

	wg.Add(concurrentReqs)
	for range concurrentReqs {
		go func() {
			defer wg.Done()
			<-start
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/transfers", bytes.NewBufferString(reqBody))
			if err != nil {
				badStatus.Add(1)
				return
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", idemKey)

			resp, err := srv.Client().Do(req)
			if err != nil {
				badStatus.Add(1)
				return
			}
			_ = resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusCreated:
				createdCount.Add(1)
			case http.StatusConflict:
				conflictCount.Add(1)
			default:
				badStatus.Add(1)
				t.Errorf("unexpected status code: %d", resp.StatusCode)
			}
		}()
	}
	close(start)
	wg.Wait()

	if badStatus.Load() != 0 {
		t.Fatalf("badStatus = %d, want 0", badStatus.Load())
	}
	if createdCount.Load() < 1 {
		t.Fatalf("expected at least 1 201 Created response, got %d (conflicts=%d)", createdCount.Load(), conflictCount.Load())
	}

	// Sequential replay must return 201 with Idempotent-Replayed: true.
	replayReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/transfers", bytes.NewBufferString(reqBody))
	replayReq.Header.Set("Authorization", "Bearer "+tok)
	replayReq.Header.Set("Content-Type", "application/json")
	replayReq.Header.Set("Idempotency-Key", idemKey)
	replayResp, err := srv.Client().Do(replayReq)
	if err != nil {
		t.Fatalf("replay request: %v", err)
	}
	_ = replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusCreated || replayResp.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("expected 201 with Idempotent-Replayed=true, got %d (%q)", replayResp.StatusCode, replayResp.Header.Get("Idempotent-Replayed"))
	}

	// Mismatched payload with same key must return 422.
	mismatchBody := fmt.Sprintf(`{"from_wallet_id":%q,"to_wallet_id":%q,"amount":9999,"currency":"USD"}`, wFrom.ID, wTo.ID)
	mismatchReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/transfers", bytes.NewBufferString(mismatchBody))
	mismatchReq.Header.Set("Authorization", "Bearer "+tok)
	mismatchReq.Header.Set("Content-Type", "application/json")
	mismatchReq.Header.Set("Idempotency-Key", idemKey)
	mismatchResp, err := srv.Client().Do(mismatchReq)
	if err != nil {
		t.Fatalf("mismatch request: %v", err)
	}
	_ = mismatchResp.Body.Close()
	if mismatchResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for reused key with different payload, got %d", mismatchResp.StatusCode)
	}

	// Verify money moved exactly once.
	balFrom, err := svc.Balance(ctx, wFrom.ID)
	if err != nil {
		t.Fatalf("Balance(from): %v", err)
	}
	balTo, err := svc.Balance(ctx, wTo.ID)
	if err != nil {
		t.Fatalf("Balance(to): %v", err)
	}
	if balFrom.Balance != 75_00 || balTo.Balance != 25_00 {
		t.Fatalf("double charge or wrong balance: from=%d to=%d, want from=7500 to=2500", balFrom.Balance, balTo.Balance)
	}
}

// TestIntegration_TransactionalOutboxAndNATSDelivery verifies that committed
// wallet transactions persist outbox events atomically and survive a temporary
// NATS outage before delivering to JetStream consumers.
func TestIntegration_TransactionalOutboxAndNATSDelivery(t *testing.T) {
	pool, _ := testutil.StartPostgres(t, "wallet")
	natsCtr, natsURL := testutil.StartNATS(t)
	ctx := context.Background()
	logger := discardLogger()

	nc, js, err := natsx.Connect(natsURL, "outbox-integration", logger)
	if err != nil {
		t.Fatalf("natsx.Connect: %v", err)
	}
	t.Cleanup(nc.Close)

	stream, err := natsx.EnsureStream(ctx, js, walletevents.StreamConfig(1), logger)
	if err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}

	svc := wallet.NewService(wallet.NewStore(pool))
	w1, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(1): %v", err)
	}
	w2, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(2): %v", err)
	}

	if _, err := svc.Deposit(ctx, w1.ID, wallet.Money{Amount: 50_00, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit: %v", err)
	}

	// Simulate NATS outage while a transfer is committed to Postgres.
	if err := natsCtr.Stop(ctx, nil); err != nil {
		t.Fatalf("stop nats container: %v", err)
	}

	if _, err := svc.Transfer(ctx, w1.ID.String(), w2.ID.String(), wallet.Money{Amount: 20_00, Currency: "USD"}); err != nil {
		t.Fatalf("Transfer during NATS outage: %v", err)
	}

	relay := outbox.NewRelay(pool, js, logger)
	if _, err := relay.PublishBatch(ctx); err == nil {
		t.Fatalf("expected PublishBatch to fail while NATS is stopped")
	}

	// Bring NATS back online and reconnect.
	if err := natsCtr.Start(ctx); err != nil {
		t.Fatalf("restart nats container: %v", err)
	}
	natsURL2, err := natsCtr.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("nats ConnectionString after restart: %v", err)
	}
	nc2, js2, err := natsx.Connect(natsURL2, "outbox-integration-2", logger)
	if err != nil {
		t.Fatalf("natsx.Connect after restart: %v", err)
	}
	t.Cleanup(nc2.Close)

	stream, err = natsx.EnsureStream(ctx, js2, walletevents.StreamConfig(1), logger)
	if err != nil {
		t.Fatalf("EnsureStream after restart: %v", err)
	}

	relay2 := outbox.NewRelay(pool, js2, logger)
	published, err := relay2.PublishBatch(ctx)
	if err != nil {
		t.Fatalf("PublishBatch after restart: %v", err)
	}
	if published < 2 {
		t.Fatalf("published = %d, want >= 2 (deposit + transfer)", published)
	}

	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream.Info: %v", err)
	}
	if info.State.Msgs != uint64(published) {
		t.Fatalf("stream msgs = %d, want %d", info.State.Msgs, published)
	}
}

type recordingSender struct {
	mu     sync.Mutex
	emails []notification.Email
}

func (r *recordingSender) Send(_ context.Context, email notification.Email) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emails = append(r.emails, email)
	return nil
}

func (r *recordingSender) Emails() []notification.Email {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]notification.Email, len(r.emails))
	copy(out, r.emails)
	return out
}

// TestIntegration_EndToEndPaymentAndNotificationFlow exercises the full stack:
// Auth register/login -> Gateway -> Wallet gRPC (create, deposit, transfer, balance)
// -> Outbox Relay -> NATS JetStream -> Notification Consumer.
func TestIntegration_EndToEndPaymentAndNotificationFlow(t *testing.T) {
	pools, _ := testutil.StartPostgresMultiDB(t, "auth", "wallet", "notification")
	_, natsURL := testutil.StartNATS(t)
	rdb, _ := testutil.StartRedis(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	logger := discardLogger()

	pub, priv := generateTestKeys(t)
	issuer, err := auth.NewTokenIssuer(priv, 15*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenIssuer: %v", err)
	}
	verifier, err := authn.NewVerifier(pub)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	// 1. Auth HTTP + gRPC servers
	authSvc := auth.NewService(pools["auth"], auth.NewPasswordHasher(), issuer, 24*time.Hour, logger)
	authMux := http.NewServeMux()
	auth.NewHandler(authSvc, verifier).RegisterRoutes(authMux)
	authHTTP := httptest.NewServer(authMux)
	t.Cleanup(authHTTP.Close)

	authLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen auth grpc: %v", err)
	}
	authGRPC := grpc.NewServer()
	authv1.RegisterAuthServiceServer(authGRPC, auth.NewGRPCServer(authSvc))
	go func() { _ = authGRPC.Serve(authLis) }()
	t.Cleanup(authGRPC.Stop)

	// 2. Wallet gRPC server
	walletStore := wallet.NewStore(pools["wallet"])
	walletSvc := wallet.NewService(walletStore)
	walletIdem := idempotency.NewStore(pools["wallet"], rdb)
	walletLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen wallet grpc: %v", err)
	}
	walletGRPC := grpc.NewServer(grpc.UnaryInterceptor(authn.UnaryInterceptor(verifier, "wallet.v1.HoldService")))
	walletv1.RegisterWalletServiceServer(walletGRPC, wallet.NewGRPCServer(walletSvc, walletIdem))
	walletv1.RegisterHoldServiceServer(walletGRPC, wallet.NewHoldGRPCServer(walletStore))
	go func() { _ = walletGRPC.Serve(walletLis) }()
	t.Cleanup(walletGRPC.Stop)

	wClient, err := walletclient.New(walletLis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("walletclient.New: %v", err)
	}
	t.Cleanup(func() { _ = wClient.Close() })

	// 3. API Gateway
	authURL, _ := url.Parse(authHTTP.URL)
	gw := gateway.New(gateway.Options{
		Logger:   logger,
		Verifier: verifier,
		AuthURL:  authURL,
		Wallet:   wClient,
	})
	gwSrv := httptest.NewServer(gw)
	t.Cleanup(gwSrv.Close)

	// 4. NATS + Outbox Relay + Notification Consumer
	nc, js, err := natsx.Connect(natsURL, "e2e-test", logger)
	if err != nil {
		t.Fatalf("natsx.Connect: %v", err)
	}
	t.Cleanup(nc.Close)

	walletStream, err := natsx.EnsureStream(ctx, js, walletevents.StreamConfig(1), logger)
	if err != nil {
		t.Fatalf("EnsureStream(wallet): %v", err)
	}
	if _, err := natsx.EnsureStream(ctx, js, notification.DLQStreamConfig(1), logger); err != nil {
		t.Fatalf("EnsureStream(dlq): %v", err)
	}

	authConn, err := grpc.NewClient(authLis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial auth grpc: %v", err)
	}
	t.Cleanup(func() { _ = authConn.Close() })

	sender := &recordingSender{}
	notifStore := notification.NewPostgresStore(pools["notification"])
	notifSvc := notification.NewService(
		notifStore,
		notification.NewGRPCUserLookup(authv1.NewAuthServiceClient(authConn)),
		notification.NewGRPCWalletOwnerLookup(wClient.Hold),
		sender,
		logger,
	)
	notifConsumer := notification.NewConsumer(notifSvc, notifStore, js, logger, 3, 50*time.Millisecond, 500*time.Millisecond)
	cc, err := notifConsumer.StartStreamConsumer(ctx, walletStream, "e2e-notif-wallet")
	if err != nil {
		t.Fatalf("StartStreamConsumer: %v", err)
	}
	t.Cleanup(cc.Stop)

	// 5. Execute E2E HTTP flow through the API Gateway
	client := gwSrv.Client()
	aliceToken := registerAndLogin(t, client, gwSrv.URL, "alice@example.com", "strong-password-1234")
	bobToken := registerAndLogin(t, client, gwSrv.URL, "bob@example.com", "strong-password-1234")

	aliceWalletID := createWalletHTTP(t, client, gwSrv.URL, aliceToken, "USD")
	bobWalletID := createWalletHTTP(t, client, gwSrv.URL, bobToken, "USD")

	depositHTTP(t, client, gwSrv.URL, aliceToken, aliceWalletID, 100_00, "USD")
	transferHTTP(t, client, gwSrv.URL, aliceToken, aliceWalletID, bobWalletID, 35_00, "USD")

	if got := getBalanceHTTP(t, client, gwSrv.URL, aliceToken, aliceWalletID); got != 65_00 {
		t.Fatalf("alice balance = %d, want 6500", got)
	}
	if got := getBalanceHTTP(t, client, gwSrv.URL, bobToken, bobWalletID); got != 35_00 {
		t.Fatalf("bob balance = %d, want 3500", got)
	}

	// Publish outbox events and wait for notification consumer to deliver emails.
	relay := outbox.NewRelay(pools["wallet"], js, logger)
	if _, err := relay.PublishBatch(ctx); err != nil {
		t.Fatalf("relay.PublishBatch: %v", err)
	}

	// Wait for notification consumer to deliver Alice's deposit notification
	// (wallet.transfer.completed.v1 is intentionally ignored by notification.Service).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(sender.Emails()) >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	emails := sender.Emails()
	if len(emails) != 1 {
		t.Fatalf("expected 1 notification email (deposit), got %d: %+v", len(emails), emails)
	}
	if emails[0].To != "alice@example.com" || !strings.Contains(emails[0].Subject, "Deposit") {
		t.Fatalf("unexpected notification email: %+v", emails[0])
	}
}

func doJSON(t *testing.T, client *http.Client, method, urlStr, token, idemKey string, body any, wantStatus int) map[string]any {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, urlStr, err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, urlStr, rdr)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, urlStr, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, urlStr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: status %d, want %d: %s", method, urlStr, resp.StatusCode, wantStatus, string(raw))
	}
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("unmarshal %s %s: %v", method, urlStr, err)
		}
	}
	return out
}

func registerAndLogin(t *testing.T, client *http.Client, baseURL, email, password string) string {
	t.Helper()
	doJSON(t, client, http.MethodPost, baseURL+"/v1/auth/register", "", "", map[string]string{
		"email": email, "password": password,
	}, http.StatusCreated)
	res := doJSON(t, client, http.MethodPost, baseURL+"/v1/auth/login", "", "", map[string]string{
		"email": email, "password": password,
	}, http.StatusOK)
	return res["access_token"].(string)
}

func createWalletHTTP(t *testing.T, client *http.Client, baseURL, token, currency string) string {
	t.Helper()
	res := doJSON(t, client, http.MethodPost, baseURL+"/v1/wallets", token, "", map[string]string{
		"currency": currency,
	}, http.StatusCreated)
	return res["id"].(string)
}

func depositHTTP(t *testing.T, client *http.Client, baseURL, token, walletID string, amount int64, currency string) {
	t.Helper()
	doJSON(t, client, http.MethodPost, baseURL+"/v1/wallets/"+walletID+"/deposits", token, "dep-"+uuid.NewString(), map[string]any{
		"amount": amount, "currency": currency,
	}, http.StatusCreated)
}

func transferHTTP(t *testing.T, client *http.Client, baseURL, token, fromID, toID string, amount int64, currency string) {
	t.Helper()
	doJSON(t, client, http.MethodPost, baseURL+"/v1/transfers", token, "tx-"+uuid.NewString(), map[string]any{
		"from_wallet_id": fromID, "to_wallet_id": toID, "amount": amount, "currency": currency,
	}, http.StatusCreated)
}

func getBalanceHTTP(t *testing.T, client *http.Client, baseURL, token, walletID string) int64 {
	t.Helper()
	res := doJSON(t, client, http.MethodGet, baseURL+"/v1/wallets/"+walletID+"/balance", token, "", nil, http.StatusOK)
	return int64(res["balance"].(float64))
}
