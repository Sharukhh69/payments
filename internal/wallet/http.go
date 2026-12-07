package wallet

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
)

// Handler exposes the wallet REST API over net/http.
type Handler struct {
	svc  *Service
	idem *idempotency.Store
}

// NewHandler creates a new wallet HTTP handler.
func NewHandler(svc *Service, idem *idempotency.Store) *Handler {
	return &Handler{svc: svc, idem: idem}
}

// RegisterRoutes registers all wallet v1 routes on mux behind authn.Require(verifier).
func (h *Handler) RegisterRoutes(mux *http.ServeMux, verifier *authn.Verifier) {
	v1 := http.NewServeMux()
	v1.Handle("POST /v1/wallets", httpx.HandlerFunc(h.createWallet))
	v1.Handle("GET /v1/wallets/{id}", httpx.HandlerFunc(h.getWallet))
	v1.Handle("GET /v1/wallets/{id}/balance", httpx.HandlerFunc(h.getBalance))
	v1.Handle("POST /v1/wallets/{id}/deposits", httpx.HandlerFunc(h.deposit))
	v1.Handle("GET /v1/wallets/{id}/entries", httpx.HandlerFunc(h.listEntries))
	v1.Handle("POST /v1/transfers", httpx.HandlerFunc(h.transfer))

	mux.Handle("/v1/", authn.Require(verifier)(v1))
}

type createWalletRequest struct {
	Currency string `json:"currency"`
}

type walletResponse struct {
	ID        uuid.UUID `json:"id"`
	OwnerID   uuid.UUID `json:"owner_id"`
	Currency  string    `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
}

func toWalletResponse(a walletdb.Account) walletResponse {
	var ownerID uuid.UUID
	if a.OwnerID != nil {
		ownerID = *a.OwnerID
	}
	return walletResponse{
		ID:        a.ID,
		OwnerID:   ownerID,
		Currency:  a.Currency,
		CreatedAt: a.CreatedAt,
	}
}

type balanceResponse struct {
	WalletID uuid.UUID `json:"wallet_id"`
	Currency string    `json:"currency"`
	Balance  int64     `json:"balance"`
}

type depositRequest struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

type depositResponse struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	WalletID      uuid.UUID `json:"wallet_id"`
	Amount        int64     `json:"amount"`
	Currency      string    `json:"currency"`
	CreatedAt     time.Time `json:"created_at"`
}

type entryResponse struct {
	ID            int64     `json:"id"`
	TransactionID uuid.UUID `json:"transaction_id"`
	Direction     string    `json:"direction"`
	Amount        int64     `json:"amount"`
	Currency      string    `json:"currency"`
	CreatedAt     time.Time `json:"created_at"`
}

type entriesPageResponse struct {
	Entries    []entryResponse `json:"entries"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

func parseWalletID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		var ve apperr.ValidationError
		ve.Add("id", "must be a valid UUID")
		return uuid.Nil, ve.Err()
	}
	return id, nil
}

func (h *Handler) createWallet(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	var req createWalletRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	acct, err := h.svc.CreateWallet(r.Context(), caller.String(), req.Currency)
	if err != nil {
		return err
	}

	w.Header().Set("Location", fmt.Sprintf("/v1/wallets/%s", acct.ID))
	return httpx.WriteJSON(w, http.StatusCreated, toWalletResponse(acct))
}

func (h *Handler) getWallet(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	id, err := parseWalletID(r)
	if err != nil {
		return err
	}

	acct, err := h.svc.As(caller).Wallet(r.Context(), id)
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusOK, toWalletResponse(acct))
}

func (h *Handler) getBalance(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	id, err := parseWalletID(r)
	if err != nil {
		return err
	}

	bal, err := h.svc.As(caller).Balance(r.Context(), id)
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusOK, balanceResponse{
		WalletID: bal.AccountID,
		Currency: bal.Currency,
		Balance:  bal.Balance,
	})
}

func (h *Handler) deposit(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	id, err := parseWalletID(r)
	if err != nil {
		return err
	}

	var req depositRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	key, err := idempotency.NewKey(r, caller.String(), req)
	if err != nil {
		return err
	}

	res, err := h.idem.Run(r.Context(), key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		posted, err := h.svc.As(caller).WithTx(tx).Deposit(ctx, id, Money{
			Amount:   req.Amount,
			Currency: req.Currency,
		})
		if err != nil {
			return idempotency.Response{}, err
		}

		return idempotency.JSON(http.StatusCreated, depositResponse{
			TransactionID: posted.Transaction.ID,
			WalletID:      id,
			Amount:        req.Amount,
			Currency:      req.Currency,
			CreatedAt:     posted.Transaction.CreatedAt,
		})
	})
	if err != nil {
		return err
	}

	return res.Write(w)
}

func (h *Handler) listEntries(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	id, err := parseWalletID(r)
	if err != nil {
		return err
	}

	limit, err := httpx.QueryInt(r, "limit", 0)
	if err != nil {
		return err
	}
	cursor := r.URL.Query().Get("cursor")

	page, err := h.svc.As(caller).Entries(r.Context(), id, limit, cursor)
	if err != nil {
		return err
	}

	items := make([]entryResponse, len(page.Entries))
	for i, e := range page.Entries {
		items[i] = entryResponse{
			ID:            e.ID,
			TransactionID: e.TransactionID,
			Direction:     string(e.Direction),
			Amount:        e.Amount,
			Currency:      e.Currency,
			CreatedAt:     e.CreatedAt,
		}
	}

	return httpx.WriteJSON(w, http.StatusOK, entriesPageResponse{
		Entries:    items,
		NextCursor: page.NextCursor,
	})
}

type transferRequest struct {
	FromWalletID string `json:"from_wallet_id"`
	ToWalletID   string `json:"to_wallet_id"`
	Amount       int64  `json:"amount"`
	Currency     string `json:"currency"`
}

type transferResponse struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	FromWalletID  uuid.UUID `json:"from_wallet_id"`
	ToWalletID    uuid.UUID `json:"to_wallet_id"`
	Amount        int64     `json:"amount"`
	Currency      string    `json:"currency"`
	CreatedAt     time.Time `json:"created_at"`
}

func (h *Handler) transfer(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	var req transferRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	key, err := idempotency.NewKey(r, caller.String(), req)
	if err != nil {
		return err
	}

	res, err := h.idem.Run(r.Context(), key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		posted, err := h.svc.As(caller).WithTx(tx).Transfer(ctx, req.FromWalletID, req.ToWalletID, Money{
			Amount:   req.Amount,
			Currency: req.Currency,
		})
		if err != nil {
			return idempotency.Response{}, err
		}

		return idempotency.JSON(http.StatusCreated, transferResponse{
			TransactionID: posted.Transaction.ID,
			FromWalletID:  uuid.MustParse(req.FromWalletID),
			ToWalletID:    uuid.MustParse(req.ToWalletID),
			Amount:        req.Amount,
			Currency:      req.Currency,
			CreatedAt:     posted.Transaction.CreatedAt,
		})
	})
	if err != nil {
		return err
	}

	return res.Write(w)
}
