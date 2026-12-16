package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/fx"
	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/wallet/walletclient"
)

const (
	maxBodyBytes    = 64 << 10 // 64 KB
	authTimeout     = 5 * time.Second
	transferTimeout = 5 * time.Second
	walletTimeout   = 3 * time.Second
)

// Options configures the API Gateway HTTP handler.
type Options struct {
	Logger      *slog.Logger
	Verifier    *authn.Verifier
	AuthURL     *url.URL
	TransferURL *url.URL
	Wallet      *walletclient.Client
	IPLimiter   *Limiter
	UserLimiter *Limiter
	CORSOrigins []string
	ReadyCheck  func(ctx context.Context) error
	Metrics     *metrics.Registry
	FX          fx.Provider
}

// New builds the complete API Gateway http.Handler.
func New(opts Options) http.Handler {
	authProxy := NewAuthProxy(opts.AuthURL, opts.Logger)

	withHopTimeout := func(timeout time.Duration, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	publicAuth := httpx.Chain(
		withHopTimeout(authTimeout, authProxy),
		opts.IPLimiter.Middleware(ClientIP, opts.Logger),
	)

	privateAuth := httpx.Chain(
		withHopTimeout(authTimeout, authProxy),
		authn.Require(opts.Verifier),
		opts.UserLimiter.Middleware(UserID, opts.Logger),
	)

	if opts.TransferURL != nil {
		transferProxy := NewServiceProxy(opts.TransferURL, "transfer", opts.Logger)
		privateTransfer := httpx.Chain(
			withHopTimeout(transferTimeout, transferProxy),
			authn.Require(opts.Verifier),
			opts.UserLimiter.Middleware(UserID, opts.Logger),
		)
		_ = privateTransfer
	}

	walletChain := func(fn httpx.HandlerFunc) http.Handler {
		return httpx.Chain(
			fn,
			authn.Require(opts.Verifier),
			opts.UserLimiter.Middleware(UserID, opts.Logger),
		)
	}

	fxProvider := opts.FX
	if fxProvider == nil {
		fxProvider = fx.NewStaticProvider()
	}
	g := &gatewayHandlers{wallet: opts.Wallet, fx: fxProvider}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_ = httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if opts.ReadyCheck != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := opts.ReadyCheck(ctx); err != nil {
				_ = httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
				return
			}
		}
		_ = httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})
	if opts.Metrics != nil {
		mux.Handle("GET /metrics", opts.Metrics.Handler())
	}

	// Public auth routes (IP rate-limited)
	mux.Handle("POST /v1/auth/register", publicAuth)
	mux.Handle("POST /v1/auth/login", publicAuth)
	mux.Handle("POST /v1/auth/refresh", publicAuth)

	// Private auth routes (JWT + user rate-limited)
	mux.Handle("POST /v1/auth/logout", privateAuth)
	mux.Handle("GET /v1/auth/me", privateAuth)

	// Private wallet/transfer routes (JWT + user rate-limited -> gRPC)
	mux.Handle("POST /v1/wallets", walletChain(g.createWallet))
	mux.Handle("GET /v1/wallets/{id}", walletChain(g.getWallet))
	mux.Handle("GET /v1/wallets/{id}/balance", walletChain(g.getBalance))
	mux.Handle("POST /v1/wallets/{id}/deposits", walletChain(g.deposit))
	mux.Handle("POST /v1/transfers", walletChain(g.transfer))
	mux.Handle("GET /v1/fx/rates", walletChain(g.listFXRates))
	mux.Handle("POST /v1/fx/quote", walletChain(g.quoteFX))

	mux.HandleFunc("/", httpx.NotFound)

	mws := []httpx.Middleware{
		httpx.RequestID,
		httpx.Tracing("gateway"),
	}
	if opts.Metrics != nil {
		mws = append(mws, opts.Metrics.HTTPMiddleware())
	}
	mws = append(mws,
		httpx.AccessLog(opts.Logger),
		httpx.Recover(opts.Logger),
		CORS(opts.CORSOrigins),
	)
	return httpx.Chain(mux, mws...)
}

type gatewayHandlers struct {
	wallet *walletclient.Client
	fx     fx.Provider
}

func walletContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(r.Context(), walletTimeout)
	if authz := r.Header.Get("Authorization"); authz != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", authz)
	}
	return ctx, cancel
}

func decodeSmallJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return httpx.NewError(http.StatusBadRequest, "bad_request", "request body must not be empty")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return maxErr
		}
		if errors.Is(err, io.EOF) {
			return httpx.NewError(http.StatusBadRequest, "bad_request", "request body must not be empty")
		}
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			return httpx.NewError(http.StatusBadRequest, "bad_request", err.Error())
		}
		return httpx.NewError(http.StatusBadRequest, "bad_request", "invalid JSON request body")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return httpx.NewError(http.StatusBadRequest, "bad_request", "request body must contain a single JSON value")
	}
	return nil
}

func forwardReplayHeader(w http.ResponseWriter, md metadata.MD) {
	if vals := md.Get("idempotent-replayed"); len(vals) > 0 && vals[0] == "true" {
		w.Header().Set("Idempotent-Replayed", "true")
	}
}

func (g *gatewayHandlers) createWallet(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Currency string `json:"currency"`
	}
	if err := decodeSmallJSON(w, r, &req); err != nil {
		return err
	}

	ctx, cancel := walletContext(r)
	defer cancel()

	resp, err := g.wallet.CreateWallet(ctx, &walletv1.CreateWalletRequest{
		Currency: req.Currency,
	})
	if err != nil {
		return FromRPC(err)
	}

	wal := resp.GetWallet()
	w.Header().Set("Location", fmt.Sprintf("/v1/wallets/%s", wal.GetId()))
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":         wal.GetId(),
		"owner_id":   wal.GetOwnerId(),
		"currency":   wal.GetCurrency(),
		"created_at": wal.GetCreateTime().AsTime(),
	})
}

func (g *gatewayHandlers) getWallet(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := walletContext(r)
	defer cancel()

	resp, err := g.wallet.GetWallet(ctx, &walletv1.GetWalletRequest{
		WalletId: r.PathValue("id"),
	})
	if err != nil {
		return FromRPC(err)
	}

	wal := resp.GetWallet()
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"id":         wal.GetId(),
		"owner_id":   wal.GetOwnerId(),
		"currency":   wal.GetCurrency(),
		"created_at": wal.GetCreateTime().AsTime(),
	})
}

func (g *gatewayHandlers) getBalance(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := walletContext(r)
	defer cancel()

	resp, err := g.wallet.GetBalance(ctx, &walletv1.GetBalanceRequest{
		WalletId: r.PathValue("id"),
	})
	if err != nil {
		return FromRPC(err)
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"wallet_id": resp.GetWalletId(),
		"currency":  resp.GetBalance().GetCurrency(),
		"balance":   resp.GetBalance().GetAmountMinor(),
	})
}

func (g *gatewayHandlers) deposit(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
	}
	if err := decodeSmallJSON(w, r, &req); err != nil {
		return err
	}

	ctx, cancel := walletContext(r)
	defer cancel()

	var hdr metadata.MD
	resp, err := g.wallet.Deposit(ctx, &walletv1.DepositRequest{
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		WalletId:       r.PathValue("id"),
		Amount: &walletv1.Money{
			AmountMinor: req.Amount,
			Currency:    req.Currency,
		},
	}, grpc.Header(&hdr))
	if err != nil {
		return FromRPC(err)
	}

	forwardReplayHeader(w, hdr)
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"transaction_id": resp.GetTransactionId(),
		"wallet_id":      resp.GetWalletId(),
		"amount":         resp.GetAmount().GetAmountMinor(),
		"currency":       resp.GetAmount().GetCurrency(),
		"created_at":     resp.GetCreateTime().AsTime(),
	})
}

func (g *gatewayHandlers) transfer(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		FromWalletID string `json:"from_wallet_id"`
		ToWalletID   string `json:"to_wallet_id"`
		Amount       int64  `json:"amount"`
		Currency     string `json:"currency"`
	}
	if err := decodeSmallJSON(w, r, &req); err != nil {
		return err
	}

	ctx, cancel := walletContext(r)
	defer cancel()

	var hdr metadata.MD
	resp, err := g.wallet.Transfer(ctx, &walletv1.TransferRequest{
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		FromWalletId:   req.FromWalletID,
		ToWalletId:     req.ToWalletID,
		Amount: &walletv1.Money{
			AmountMinor: req.Amount,
			Currency:    req.Currency,
		},
	}, grpc.Header(&hdr))
	if err != nil {
		return FromRPC(err)
	}

	forwardReplayHeader(w, hdr)
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"transaction_id": resp.GetTransactionId(),
		"from_wallet_id": resp.GetFromWalletId(),
		"to_wallet_id":   resp.GetToWalletId(),
		"amount":         resp.GetAmount().GetAmountMinor(),
		"currency":       resp.GetAmount().GetCurrency(),
		"created_at":     resp.GetCreateTime().AsTime(),
	})
}

func (g *gatewayHandlers) listFXRates(w http.ResponseWriter, r *http.Request) error {
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if from != "" || to != "" {
		quote, err := g.fx.Quote(r.Context(), from, to)
		if err != nil {
			var ve apperr.ValidationError
			ve.Add("currency", err.Error())
			return ve.Err()
		}
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"from_currency": quote.FromCurrency,
			"to_currency":   quote.ToCurrency,
			"fx_rate":       quote.FormatRate(),
			"rate_micros":   quote.RateMicros,
			"source":        quote.Source,
			"quoted_at":     quote.QuotedAt,
		})
	}

	type lister interface {
		ListQuotes(ctx context.Context) []fx.Quote
	}
	var quotes []fx.Quote
	if l, ok := g.fx.(lister); ok {
		quotes = l.ListQuotes(r.Context())
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"currencies": fx.AllCurrencies(),
		"rates":      quotes,
	})
}

func (g *gatewayHandlers) quoteFX(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		FromCurrency string `json:"from_currency"`
		ToCurrency   string `json:"to_currency"`
		Amount       int64  `json:"amount"`
	}
	if err := decodeSmallJSON(w, r, &req); err != nil {
		return err
	}

	var ve apperr.ValidationError
	if !fx.IsSupported(req.FromCurrency) {
		ve.Add("from_currency", fmt.Sprintf("unsupported currency %q", req.FromCurrency))
	}
	if !fx.IsSupported(req.ToCurrency) {
		ve.Add("to_currency", fmt.Sprintf("unsupported currency %q", req.ToCurrency))
	}
	if req.Amount <= 0 {
		ve.Add("amount", "must be positive")
	}
	if err := ve.Err(); err != nil {
		return err
	}

	quote, err := g.fx.Quote(r.Context(), req.FromCurrency, req.ToCurrency)
	if err != nil {
		ve.Add("currency", err.Error())
		return ve.Err()
	}
	targetAmount, err := quote.Convert(req.Amount)
	if err != nil {
		ve.Add("amount", err.Error())
		return ve.Err()
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"source_amount":   req.Amount,
		"source_currency": quote.FromCurrency,
		"target_amount":   targetAmount,
		"target_currency": quote.ToCurrency,
		"fx_rate":         quote.FormatRate(),
		"rate_micros":     quote.RateMicros,
		"source":          quote.Source,
		"quoted_at":       quote.QuotedAt,
	})
}
