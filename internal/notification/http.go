package notification

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

// Handler exposes internal/admin HTTP endpoints for inspecting and replaying
// dead-lettered notifications.
type Handler struct {
	svc *Service
}

// NewHandler creates a notification HTTP Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// RegisterRoutes registers all notification admin routes on mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("GET /internal/dlq", httpx.HandlerFunc(h.listDLQ))
	mux.Handle("GET /internal/dlq/{id}", httpx.HandlerFunc(h.getDLQ))
	mux.Handle("POST /internal/dlq/{id}/replay", httpx.HandlerFunc(h.replayOne))
	mux.Handle("POST /internal/dlq/replay", httpx.HandlerFunc(h.replayPending))
}

func (h *Handler) listDLQ(w http.ResponseWriter, r *http.Request) error {
	status := r.URL.Query().Get("status")
	if status != "" && status != "pending" && status != "resolved" {
		var ve apperr.ValidationError
		ve.Add("status", "must be 'pending' or 'resolved'")
		return ve.Err()
	}

	limit, err := httpx.QueryInt(r, "limit", 50)
	if err != nil {
		return err
	}
	offset, err := httpx.QueryInt(r, "offset", 0)
	if err != nil {
		return err
	}

	items, err := h.svc.ListDeadLetters(r.Context(), status, int32(limit), int32(offset))
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
	})
}

func (h *Handler) getDLQ(w http.ResponseWriter, r *http.Request) error {
	id, err := parseUUIDPath(r.PathValue("id"))
	if err != nil {
		return err
	}

	item, err := h.svc.GetDeadLetter(r.Context(), id)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, item)
}

func (h *Handler) replayOne(w http.ResponseWriter, r *http.Request) error {
	id, err := parseUUIDPath(r.PathValue("id"))
	if err != nil {
		return err
	}

	item, err := h.svc.ReplayDeadLetter(r.Context(), id)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return err
		}
		return httpx.NewError(http.StatusBadGateway, "replay_failed", err.Error())
	}
	return httpx.WriteJSON(w, http.StatusOK, item)
}

func (h *Handler) replayPending(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.QueryInt(r, "limit", 50)
	if err != nil {
		return err
	}

	items, errs := h.svc.ReplayPendingDeadLetters(r.Context(), int32(limit))
	errMsgs := make([]string, 0, len(errs))
	for _, e := range errs {
		errMsgs = append(errMsgs, e.Error())
	}

	replayed := 0
	for _, it := range items {
		if it.Status == "resolved" {
			replayed++
		}
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"replayed": replayed,
		"failed":   len(errs),
		"items":    items,
		"errors":   errMsgs,
	})
}

func parseUUIDPath(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("id", "must be a valid non-nil UUID")
		return uuid.Nil, ve.Err()
	}
	return id, nil
}
