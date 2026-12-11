package transfer

import (
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/transfer/transferdb"
)

const maxTransferAmount = int64(100_000_000)

// Handler exposes the transfer saga REST API over net/http.
type Handler struct {
	store *Store
	orch  *Orchestrator
}

// NewHandler creates a transfer HTTP handler. orch may be nil in unit tests.
func NewHandler(store *Store, orch *Orchestrator) *Handler {
	return &Handler{store: store, orch: orch}
}

// RegisterRoutes mounts /v1/transfers routes behind authn.Require(verifier).
func (h *Handler) RegisterRoutes(mux *http.ServeMux, verifier *authn.Verifier) {
	v1 := http.NewServeMux()
	v1.Handle("POST /v1/transfers", httpx.HandlerFunc(h.createTransfer))
	v1.Handle("GET /v1/transfers/{id}", httpx.HandlerFunc(h.getTransfer))

	mux.Handle("/v1/", authn.Require(verifier)(v1))
}

type createTransferRequest struct {
	FromWalletID string `json:"from_wallet_id"`
	ToWalletID   string `json:"to_wallet_id"`
	Amount       int64  `json:"amount"`
	Currency     string `json:"currency"`
}

type transferResponse struct {
	ID            uuid.UUID `json:"id"`
	FromWalletID  uuid.UUID `json:"from_wallet_id"`
	ToWalletID    uuid.UUID `json:"to_wallet_id"`
	Amount        int64     `json:"amount"`
	Currency      string    `json:"currency"`
	State         string    `json:"state"`
	FailureReason *string   `json:"failure_reason,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func toTransferResponse(t transferdb.Transfer) transferResponse {
	var failureReason *string
	if t.FailureReason.Valid {
		s := t.FailureReason.String
		failureReason = &s
	}
	return transferResponse{
		ID:            t.ID,
		FromWalletID:  t.FromWalletID,
		ToWalletID:    t.ToWalletID,
		Amount:        t.Amount,
		Currency:      t.Currency,
		State:         t.State,
		FailureReason: failureReason,
		CreatedAt:     t.CreatedAt,
		UpdatedAt:     t.UpdatedAt,
	}
}

func isValidCurrency(c string) bool {
	if len(c) != 3 {
		return false
	}
	for i := range 3 {
		if c[i] < 'A' || c[i] > 'Z' {
			return false
		}
	}
	return true
}

func (h *Handler) createTransfer(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	idemKey := r.Header.Get("Idempotency-Key")
	if len(idemKey) == 0 || len(idemKey) > 255 {
		return httpx.NewError(
			http.StatusBadRequest,
			"idempotency_key_required",
			"Idempotency-Key header is required and must be 1-255 characters",
		)
	}

	var req createTransferRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	var ve apperr.ValidationError
	fromID, err := uuid.Parse(req.FromWalletID)
	if err != nil || fromID == uuid.Nil {
		ve.Add("from_wallet_id", "must be a valid non-nil UUID")
	}
	toID, err := uuid.Parse(req.ToWalletID)
	if err != nil || toID == uuid.Nil {
		ve.Add("to_wallet_id", "must be a valid non-nil UUID")
	}
	if fromID != uuid.Nil && toID != uuid.Nil && fromID == toID {
		ve.Add("to_wallet_id", "must be different from from_wallet_id")
	}
	if req.Amount <= 0 || req.Amount > maxTransferAmount {
		ve.Add("amount", fmt.Sprintf("must be between 1 and %d", maxTransferAmount))
	}
	if !isValidCurrency(req.Currency) {
		ve.Add("currency", "must be a 3-letter uppercase ISO currency code")
	}
	if err := ve.Err(); err != nil {
		return err
	}

	t, replayed, err := h.store.Create(r.Context(), CreateParams{
		UserID:         caller,
		IdempotencyKey: idemKey,
		FromWalletID:   fromID,
		ToWalletID:     toID,
		Amount:         req.Amount,
		Currency:       req.Currency,
	})
	if err != nil {
		return err
	}

	if !replayed && h.orch != nil {
		o := h.orch
		o.Notify()
	}

	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.Header().Set("Location", fmt.Sprintf("/v1/transfers/%s", t.ID))
	return httpx.WriteJSON(w, http.StatusAccepted, toTransferResponse(t))
}

func (h *Handler) getTransfer(w http.ResponseWriter, r *http.Request) error {
	caller, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("id", "must be a valid non-nil UUID")
		return ve.Err()
	}

	t, err := h.store.GetByID(r.Context(), caller, id)
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusOK, toTransferResponse(t))
}
