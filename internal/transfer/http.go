package transfer

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/fx"
	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/risk"
	"github.com/sharukhh69/payment/internal/transfer/transferdb"
)

const maxTransferAmount = int64(100_000_000)

// Handler exposes the transfer saga REST API over net/http.
type Handler struct {
	store *Store
	orch  *Orchestrator
	fx    fx.Provider
	risk  risk.Evaluator
}

// NewHandler creates a transfer HTTP handler. orch may be nil in unit tests.
func NewHandler(store *Store, orch *Orchestrator) *Handler {
	return &Handler{store: store, orch: orch, fx: fx.NewStaticProvider()}
}

// SetFXProvider overrides the FX rate provider used for cross-currency transfers.
func (h *Handler) SetFXProvider(p fx.Provider) {
	if p != nil {
		h.fx = p
	}
}

// SetRiskEvaluator attaches a pre-transfer risk evaluator.
func (h *Handler) SetRiskEvaluator(e risk.Evaluator) {
	h.risk = e
}

// RegisterRoutes mounts /v1/transfers and /v1/fx routes behind authn.Require(verifier).
func (h *Handler) RegisterRoutes(mux *http.ServeMux, verifier *authn.Verifier) {
	v1 := http.NewServeMux()
	v1.Handle("POST /v1/transfers", httpx.HandlerFunc(h.createTransfer))
	v1.Handle("GET /v1/transfers/{id}", httpx.HandlerFunc(h.getTransfer))
	v1.Handle("POST /v1/transfers/{id}/review", httpx.HandlerFunc(h.reviewTransfer))
	v1.Handle("GET /v1/fx/rates", httpx.HandlerFunc(h.listFXRates))
	v1.Handle("POST /v1/fx/quote", httpx.HandlerFunc(h.quoteFX))

	mux.Handle("/v1/", authn.Require(verifier)(v1))
}

type createTransferRequest struct {
	FromWalletID   string `json:"from_wallet_id"`
	ToWalletID     string `json:"to_wallet_id"`
	Amount         int64  `json:"amount"`
	Currency       string `json:"currency"`
	TargetCurrency string `json:"target_currency,omitempty"`
}

type transferResponse struct {
	ID             uuid.UUID  `json:"id"`
	FromWalletID   uuid.UUID  `json:"from_wallet_id"`
	ToWalletID     uuid.UUID  `json:"to_wallet_id"`
	Amount         int64      `json:"amount"`
	Currency       string     `json:"currency"`
	TargetAmount   *int64     `json:"target_amount,omitempty"`
	TargetCurrency *string    `json:"target_currency,omitempty"`
	FXRate         *string    `json:"fx_rate,omitempty"`
	QuotedAt       *time.Time `json:"quoted_at,omitempty"`
	State          string     `json:"state"`
	FailureReason  *string    `json:"failure_reason,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func toTransferResponse(t transferdb.Transfer) transferResponse {
	var failureReason *string
	if t.FailureReason.Valid {
		s := t.FailureReason.String
		failureReason = &s
	}
	var targetAmount *int64
	if t.TargetAmount.Valid {
		v := t.TargetAmount.Int64
		targetAmount = &v
	}
	var targetCurrency *string
	if t.TargetCurrency.Valid {
		s := t.TargetCurrency.String
		targetCurrency = &s
	}
	var fxRate *string
	if t.FxRate.Valid {
		s := t.FxRate.String
		fxRate = &s
	}
	return transferResponse{
		ID:             t.ID,
		FromWalletID:   t.FromWalletID,
		ToWalletID:     t.ToWalletID,
		Amount:         t.Amount,
		Currency:       t.Currency,
		TargetAmount:   targetAmount,
		TargetCurrency: targetCurrency,
		FXRate:         fxRate,
		QuotedAt:       t.QuotedAt,
		State:          t.State,
		FailureReason:  failureReason,
		CreatedAt:      t.CreatedAt,
		UpdatedAt:      t.UpdatedAt,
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
	targetCurrency := req.TargetCurrency
	if targetCurrency == "" {
		targetCurrency = req.Currency
	} else if !isValidCurrency(targetCurrency) {
		ve.Add("target_currency", "must be a 3-letter uppercase ISO currency code")
	}
	if err := ve.Err(); err != nil {
		return err
	}

	targetAmount := req.Amount
	fxRate := "1.000000"
	fxRateMicros := fx.RateScale
	quotedAt := time.Now().UTC()
	if targetCurrency != req.Currency {
		provider := h.fx
		if provider == nil {
			provider = fx.NewStaticProvider()
		}
		quote, qErr := provider.Quote(r.Context(), req.Currency, targetCurrency)
		if qErr != nil {
			ve.Add("target_currency", qErr.Error())
			return ve.Err()
		}
		converted, cErr := quote.Convert(req.Amount)
		if cErr != nil {
			ve.Add("amount", cErr.Error())
			return ve.Err()
		}
		targetAmount = converted
		fxRate = quote.FormatRate()
		fxRateMicros = quote.RateMicros
		if !quote.QuotedAt.IsZero() {
			quotedAt = quote.QuotedAt
		}
	}

	t, replayed, err := h.store.Create(r.Context(), CreateParams{
		UserID:         caller,
		IdempotencyKey: idemKey,
		FromWalletID:   fromID,
		ToWalletID:     toID,
		Amount:         req.Amount,
		Currency:       req.Currency,
		TargetAmount:   targetAmount,
		TargetCurrency: targetCurrency,
		FXRate:         fxRate,
		FXRateMicros:   fxRateMicros,
		QuotedAt:       quotedAt,
	})
	if err != nil {
		return err
	}

	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
		if State(t.State) == StateDeclined {
			reason := "transfer declined by risk policy"
			if t.FailureReason.Valid && t.FailureReason.String != "" {
				reason = t.FailureReason.String
			}
			return httpx.NewError(http.StatusUnprocessableEntity, "transfer_declined", reason)
		}
		w.Header().Set("Location", fmt.Sprintf("/v1/transfers/%s", t.ID))
		return httpx.WriteJSON(w, http.StatusAccepted, toTransferResponse(t))
	}

	if h.risk != nil {
		res, rErr := h.risk.Evaluate(r.Context(), risk.Input{
			TransferID:     t.ID,
			UserID:         caller,
			FromWalletID:   fromID,
			ToWalletID:     toID,
			Amount:         req.Amount,
			Currency:       req.Currency,
			TargetAmount:   targetAmount,
			TargetCurrency: targetCurrency,
			IdempotencyKey: idemKey,
		})
		if rErr != nil {
			return fmt.Errorf("evaluate transfer risk: %w", rErr)
		}
		if saveErr := h.store.SaveRiskAssessment(r.Context(), t.ID, res); saveErr != nil {
			return saveErr
		}

		switch res.Decision {
		case risk.DecisionDecline:
			reason := res.FormatReasons()
			if _, advErr := h.store.Advance(r.Context(), t.ID, StatePending, t.Version, StateDeclined, &reason, time.Now().UTC()); advErr != nil {
				return advErr
			}
			return httpx.NewError(http.StatusUnprocessableEntity, "transfer_declined", reason)
		case risk.DecisionReview:
			reason := res.FormatReasons()
			updated, advErr := h.store.Advance(r.Context(), t.ID, StatePending, t.Version, StatePendingReview, &reason, time.Now().UTC())
			if advErr != nil {
				return advErr
			}
			w.Header().Set("Location", fmt.Sprintf("/v1/transfers/%s", updated.ID))
			return httpx.WriteJSON(w, http.StatusAccepted, toTransferResponse(updated))
		}
	}

	if h.orch != nil {
		o := h.orch
		o.Notify()
	}

	w.Header().Set("Location", fmt.Sprintf("/v1/transfers/%s", t.ID))
	return httpx.WriteJSON(w, http.StatusAccepted, toTransferResponse(t))
}

func (h *Handler) reviewTransfer(w http.ResponseWriter, r *http.Request) error {
	reviewer, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("id", "must be a valid non-nil UUID")
		return ve.Err()
	}

	var req struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Action != "approve" && req.Action != "reject" {
		var ve apperr.ValidationError
		ve.Add("action", "must be 'approve' or 'reject'")
		return ve.Err()
	}

	approve := req.Action == "approve"
	updated, err := h.store.ReviewTransfer(r.Context(), id, reviewer, approve, req.Note)
	if err != nil {
		return err
	}
	if approve && h.orch != nil {
		o := h.orch
		o.Notify()
	}
	return httpx.WriteJSON(w, http.StatusOK, toTransferResponse(updated))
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

type fxQuoteRequest struct {
	FromCurrency string `json:"from_currency"`
	ToCurrency   string `json:"to_currency"`
	Amount       int64  `json:"amount"`
}

func (h *Handler) listFXRates(w http.ResponseWriter, r *http.Request) error {
	provider := h.fx
	if provider == nil {
		provider = fx.NewStaticProvider()
	}

	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if from != "" || to != "" {
		quote, err := provider.Quote(r.Context(), from, to)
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
	if l, ok := provider.(lister); ok {
		quotes = l.ListQuotes(r.Context())
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"currencies": fx.AllCurrencies(),
		"rates":      quotes,
	})
}

func (h *Handler) quoteFX(w http.ResponseWriter, r *http.Request) error {
	var req fxQuoteRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	var ve apperr.ValidationError
	if !fx.IsSupported(req.FromCurrency) {
		ve.Add("from_currency", fmt.Sprintf("unsupported currency %q", req.FromCurrency))
	}
	if !fx.IsSupported(req.ToCurrency) {
		ve.Add("to_currency", fmt.Sprintf("unsupported currency %q", req.ToCurrency))
	}
	if req.Amount <= 0 || req.Amount > maxTransferAmount {
		ve.Add("amount", fmt.Sprintf("must be between 1 and %d", maxTransferAmount))
	}
	if err := ve.Err(); err != nil {
		return err
	}

	provider := h.fx
	if provider == nil {
		provider = fx.NewStaticProvider()
	}
	quote, err := provider.Quote(r.Context(), req.FromCurrency, req.ToCurrency)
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
