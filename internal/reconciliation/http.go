package reconciliation

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

// Handler exposes internal/admin HTTP endpoints for triggering and inspecting
// reconciliation runs.
type Handler struct {
	runner *Runner
}

// NewHandler creates an HTTP Handler backed by runner.
func NewHandler(runner *Runner) *Handler {
	return &Handler{runner: runner}
}

// RegisterRoutes mounts the reconciliation admin endpoints on mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("POST /admin/reconciliation/run", httpx.HandlerFunc(h.triggerRun))
	mux.Handle("GET /admin/reconciliation/runs", httpx.HandlerFunc(h.listRuns))
	mux.Handle("GET /admin/reconciliation/runs/{id}", httpx.HandlerFunc(h.getRun))
}

type triggerRunRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (h *Handler) triggerRun(w http.ResponseWriter, r *http.Request) error {
	var req triggerRunRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &req); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}

	start, end := DefaultWindow(time.Now())
	if req.From != "" || req.To != "" {
		var ve apperr.ValidationError
		var err error
		if req.From != "" {
			start, err = ParseTimestamp(req.From)
			if err != nil {
				ve.Add("from", "must be RFC3339 or YYYY-MM-DD")
			}
		}
		if req.To != "" {
			end, err = ParseTimestamp(req.To)
			if err != nil {
				ve.Add("to", "must be RFC3339 or YYYY-MM-DD")
			}
		}
		if err := ve.Err(); err != nil {
			return err
		}
	}

	report, err := h.runner.Run(r.Context(), start, end)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, report)
}

func (h *Handler) listRuns(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.QueryInt(r, "limit", 20)
	if err != nil {
		return err
	}
	offset, err := httpx.QueryInt(r, "offset", 0)
	if err != nil {
		return err
	}

	runs, err := h.runner.ListRuns(r.Context(), limit, offset)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) getRun(w http.ResponseWriter, r *http.Request) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("id", "must be a valid UUID")
		return ve.Err()
	}

	report, err := h.runner.GetRun(r.Context(), id)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, report)
}

// ParseTimestamp parses an RFC3339 timestamp or a YYYY-MM-DD UTC date.
func ParseTimestamp(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, errors.New("invalid timestamp")
}
