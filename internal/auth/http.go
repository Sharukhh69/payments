package auth

import (
	"net/http"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

// Handler exposes the auth REST API over net/http.
type Handler struct {
	svc      *Service
	verifier *authn.Verifier
}

// NewHandler creates an auth HTTP Handler.
func NewHandler(svc *Service, verifier *authn.Verifier) *Handler {
	return &Handler{svc: svc, verifier: verifier}
}

// RegisterRoutes registers all auth v1 routes on mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("POST /v1/auth/register", httpx.HandlerFunc(h.register))
	mux.Handle("POST /v1/auth/login", httpx.HandlerFunc(h.login))
	mux.Handle("POST /v1/auth/refresh", httpx.HandlerFunc(h.refresh))
	mux.Handle("POST /v1/auth/logout", httpx.HandlerFunc(h.logout))
	mux.Handle("GET /v1/auth/me", authn.Require(h.verifier)(httpx.HandlerFunc(h.me)))
}

type credentialsRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) error {
	var req credentialsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	user, err := h.svc.Register(r.Context(), req.Email, req.Password)
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusCreated, user)
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) error {
	var req credentialsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	pair, err := h.svc.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusOK, pair)
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) error {
	var req refreshRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	pair, err := h.svc.Refresh(r.Context(), req.RefreshToken)
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusOK, pair)
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) error {
	var req refreshRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	if err := h.svc.Logout(r.Context(), req.RefreshToken); err != nil {
		return err
	}

	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) error {
	uid, ok := authn.UserID(r.Context())
	if !ok {
		return apperr.ErrUnauthenticated
	}

	user, err := h.svc.Me(r.Context(), uid)
	if err != nil {
		return err
	}

	return httpx.WriteJSON(w, http.StatusOK, user)
}
