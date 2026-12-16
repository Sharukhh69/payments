package webhook

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

// Handler exposes webhook subscription and delivery inspection HTTP endpoints.
type Handler struct {
	store Store
}

// NewHandler creates a webhook HTTP Handler backed by store.
func NewHandler(store Store) *Handler {
	return &Handler{store: store}
}

// RegisterRoutes mounts /v1/webhooks routes behind authn.Require(verifier).
func (h *Handler) RegisterRoutes(mux *http.ServeMux, verifier *authn.Verifier) {
	v1 := h.routesMux()
	mux.Handle("/v1/webhooks", authn.Require(verifier)(v1))
	mux.Handle("/v1/webhooks/", authn.Require(verifier)(v1))
}

// RegisterInternalRoutes mounts /v1/webhooks routes directly on mux without JWT middleware
// (for internal service-to-service or local admin use).
func (h *Handler) RegisterInternalRoutes(mux *http.ServeMux) {
	v1 := h.routesMux()
	mux.Handle("/v1/webhooks", v1)
	mux.Handle("/v1/webhooks/", v1)
}

func (h *Handler) routesMux() *http.ServeMux {
	v1 := http.NewServeMux()
	v1.Handle("POST /v1/webhooks", httpx.HandlerFunc(h.createSubscription))
	v1.Handle("GET /v1/webhooks", httpx.HandlerFunc(h.listSubscriptions))
	v1.Handle("DELETE /v1/webhooks/{id}", httpx.HandlerFunc(h.deactivateSubscription))
	v1.Handle("GET /v1/webhooks/deliveries", httpx.HandlerFunc(h.listDeliveries))
	return v1
}

type createSubscriptionRequest struct {
	URL        string   `json:"url"`
	Secret     string   `json:"secret"`
	EventTypes []string `json:"event_types"`
	Active     *bool    `json:"active"`
}

func (h *Handler) createSubscription(w http.ResponseWriter, r *http.Request) error {
	var req createSubscriptionRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	var ve apperr.ValidationError
	parsed, err := url.ParseRequestURI(req.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		ve.Add("url", "must be a valid http or https URL")
	}
	if len(req.Secret) < 16 {
		ve.Add("secret", "must be at least 16 characters")
	}
	if err := ve.Err(); err != nil {
		return err
	}

	active := true
	if req.Active != nil {
		active = *req.Active
	}

	sub, err := h.store.CreateSubscription(r.Context(), CreateSubscriptionParams{
		URL:        req.URL,
		Secret:     req.Secret,
		EventTypes: req.EventTypes,
		Active:     active,
	})
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusCreated, sub)
}

func (h *Handler) listSubscriptions(w http.ResponseWriter, r *http.Request) error {
	subs, err := h.store.ListSubscriptions(r.Context())
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"webhooks": subs})
}

func (h *Handler) deactivateSubscription(w http.ResponseWriter, r *http.Request) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("id", "must be a valid non-nil UUID")
		return ve.Err()
	}

	sub, err := h.store.DeactivateSubscription(r.Context(), id)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, sub)
}

func (h *Handler) listDeliveries(w http.ResponseWriter, r *http.Request) error {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > 200 {
			var ve apperr.ValidationError
			ve.Add("limit", "must be an integer between 1 and 200")
			return ve.Err()
		}
		limit = n
	}

	deliveries, err := h.store.ListRecentDeliveries(r.Context(), limit)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"deliveries": deliveries})
}
