package pprof

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	httppprof "net/http/pprof"
	"time"
)

// Server runs an isolated net/http/pprof HTTP server bound to a private/loopback
// address. It is never attached to public API routers.
type Server struct {
	srv    *http.Server
	logger *slog.Logger
}

// Start starts the pprof server when enabled is true. When enabled is false, it
// returns nil and does nothing.
func Start(enabled bool, addr string, logger *slog.Logger) *Server {
	if !enabled {
		return nil
	}
	if addr == "" {
		addr = "127.0.0.1:6060"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/", httppprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", httppprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", httppprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", httppprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", httppprof.Trace)

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		if logger != nil {
			logger.Info("pprof server listening", "addr", addr)
		}
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) && logger != nil {
			logger.Warn("pprof server stopped", "err", err)
		}
	}()

	return &Server{srv: srv, logger: logger}
}

// Shutdown gracefully stops the pprof server. Safe to call on a nil receiver.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil || s.srv == nil {
		return nil
	}
	return s.srv.Shutdown(ctx)
}
