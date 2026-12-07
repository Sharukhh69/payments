package wallet_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/auth"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/grpcx"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/wallet"
	"github.com/sharukhh69/payment/internal/wallet/walletclient"
)

func setupGRPCBufconn(t *testing.T) (*walletclient.Client, *grpc.ClientConn, *wallet.Service, string) {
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
	token, err := issuer.IssueAccessToken(uuid.New())
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}

	logger := logging.New(logging.Options{
		Service: "wallet-grpc-test",
		Level:   slog.LevelError,
		Format:  "json",
		Out:     io.Discard,
	})

	store := wallet.NewStore(pool)
	svc := wallet.NewService(store)
	idemStore := idempotency.NewStore(pool, nil)

	lis := bufconn.Listen(1024 * 1024)
	srv := grpcx.NewServer(
		logger,
		authn.UnaryInterceptor(verifier, healthpb.Health_ServiceDesc.ServiceName),
	)
	walletv1.RegisterWalletServiceServer(srv, wallet.NewGRPCServer(svc, idemStore))

	healthSrv := health.NewServer()
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(srv, healthSrv)

	go func() {
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		healthSrv.Shutdown()
		srv.Stop()
		_ = lis.Close()
	})

	dialer := grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	})

	client, err := walletclient.New(
		"passthrough:///bufnet",
		dialer,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("walletclient.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	rawConn, err := grpc.NewClient(
		"passthrough:///bufnet",
		dialer,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient(raw): %v", err)
	}
	t.Cleanup(func() { _ = rawConn.Close() })

	return client, rawConn, svc, token
}

func TestWalletGRPCAuthAndHealth(t *testing.T) {
	client, rawConn, _, token := setupGRPCBufconn(t)
	ctx := context.Background()

	// Unauthenticated WalletService call -> Unauthenticated
	_, err := client.GetWallet(ctx, &walletv1.GetWalletRequest{WalletId: uuid.NewString()})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauthenticated GetWallet code = %s, want Unauthenticated (%v)", status.Code(err), err)
	}

	// Public Health check without token -> SERVING
	hc := healthpb.NewHealthClient(rawConn)
	hResp, err := hc.Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("Health.Check: %v", err)
	}
	if hResp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("health status = %s, want SERVING", hResp.GetStatus())
	}

	// Authenticated GetWallet on missing UUID -> NotFound
	authCtx := authn.WithToken(ctx, token)
	_, err = client.GetWallet(authCtx, &walletv1.GetWalletRequest{WalletId: uuid.NewString()})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("missing GetWallet code = %s, want NotFound (%v)", status.Code(err), err)
	}
}

func TestWalletGRPCErrDetailsAndIdempotentTransfer(t *testing.T) {
	client, _, svc, token := setupGRPCBufconn(t)
	ctx := authn.WithToken(context.Background(), token)

	fromW, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(from): %v", err)
	}
	toW, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(to): %v", err)
	}
	if _, err := svc.Deposit(ctx, fromW.ID, wallet.Money{Amount: 5000, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit: %v", err)
	}

	// 1. InvalidArgument with errdetails.BadRequest
	_, err = client.GetWallet(ctx, &walletv1.GetWalletRequest{WalletId: "not-a-uuid"})
	st := status.Convert(err)
	if st.Code() != codes.InvalidArgument {
		t.Fatalf("bad uuid code = %s, want InvalidArgument", st.Code())
	}
	var foundBadReq bool
	for _, d := range st.Details() {
		if br, ok := d.(*errdetails.BadRequest); ok && len(br.FieldViolations) > 0 {
			foundBadReq = br.FieldViolations[0].Field == "wallet_id"
		}
	}
	if !foundBadReq {
		t.Fatalf("expected BadRequest errdetails for wallet_id, got %+v", st.Details())
	}

	// 2. FailedPrecondition with errdetails.ErrorInfo (insufficient_funds)
	_, err = client.Transfer(ctx, &walletv1.TransferRequest{
		IdempotencyKey: "grpc-insuff-" + uuid.NewString(),
		FromWalletId:   fromW.ID.String(),
		ToWalletId:     toW.ID.String(),
		Amount:         &walletv1.Money{AmountMinor: 99999, Currency: "USD"},
	})
	st = status.Convert(err)
	if st.Code() != codes.FailedPrecondition {
		t.Fatalf("insufficient funds code = %s, want FailedPrecondition (%v)", st.Code(), err)
	}
	var foundErrInfo bool
	for _, d := range st.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			foundErrInfo = ei.Domain == "payments" && ei.Reason == "insufficient_funds"
		}
	}
	if !foundErrInfo {
		t.Fatalf("expected ErrorInfo(payments, insufficient_funds), got %+v", st.Details())
	}

	// 3. Idempotent Transfer + Replay
	idemKey := "grpc-transfer-" + uuid.NewString()
	req := &walletv1.TransferRequest{
		IdempotencyKey: idemKey,
		FromWalletId:   fromW.ID.String(),
		ToWalletId:     toW.ID.String(),
		Amount:         &walletv1.Money{AmountMinor: 1500, Currency: "USD"},
	}

	var hdr1 metadata.MD
	resp1, err := client.Transfer(ctx, req, grpc.Header(&hdr1))
	if err != nil {
		t.Fatalf("Transfer(1): %v", err)
	}
	if vals := hdr1.Get("idempotent-replayed"); len(vals) != 0 {
		t.Fatalf("expected no idempotent-replayed header on first call, got %v", vals)
	}

	var hdr2 metadata.MD
	resp2, err := client.Transfer(ctx, req, grpc.Header(&hdr2))
	if err != nil {
		t.Fatalf("Transfer(2): %v", err)
	}
	if resp2.GetTransactionId() != resp1.GetTransactionId() {
		t.Fatalf("replayed transaction_id = %s, want %s", resp2.GetTransactionId(), resp1.GetTransactionId())
	}
	if vals := hdr2.Get("idempotent-replayed"); len(vals) != 1 || vals[0] != "true" {
		t.Fatalf("expected idempotent-replayed: true on replay, got %v", vals)
	}

	balResp, err := client.GetBalance(ctx, &walletv1.GetBalanceRequest{WalletId: fromW.ID.String()})
	if err != nil {
		t.Fatalf("GetBalance: %v", err)
	}
	if balResp.GetBalance().GetAmountMinor() != 3500 {
		t.Fatalf("from balance = %d, want 3500", balResp.GetBalance().GetAmountMinor())
	}
}
