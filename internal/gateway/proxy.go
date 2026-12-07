package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/sharukhh69/payment/internal/platform/httpx"
)

// NewAuthProxy builds a reverse proxy targeting the auth service with stripped
// untrusted forwarding headers, X-Request-Id propagation, tuned connection
// pooling, and JSON 502/504 error responses.
func NewAuthProxy(target *url.URL, logger *slog.Logger) *httputil.ReverseProxy {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   2 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 100,
		IdleConnTimeout:     90 * time.Second,
	}

	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.In.Header.Del("X-Forwarded-For")
			pr.In.Header.Del("X-Forwarded-Host")
			pr.In.Header.Del("X-Forwarded-Proto")
			pr.In.Header.Del("Forwarded")

			pr.SetURL(target)
			pr.SetXForwarded()
			if id := httpx.RequestIDFromContext(pr.In.Context()); id != "" {
				pr.Out.Header.Set("X-Request-Id", id)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// Avoid duplicate X-Request-Id headers; the gateway's RequestID
			// middleware already sets the authoritative header.
			resp.Header.Del("X-Request-Id")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if logger != nil {
				logger.ErrorContext(r.Context(), "auth proxy error", "err", err)
			}
			var netErr net.Error
			if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
				httpx.Error(w, r, httpx.NewError(http.StatusGatewayTimeout, "gateway_timeout", "upstream auth service timed out"))
				return
			}
			httpx.Error(w, r, httpx.NewError(http.StatusBadGateway, "bad_gateway", "upstream auth service unavailable"))
		},
	}
}
