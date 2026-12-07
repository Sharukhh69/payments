package gateway

import (
	"context"
	_ "embed"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sharukhh69/payment/internal/platform/authn"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

//go:embed ratelimit.lua
var rateLimitLua string

var rateLimitScript = redis.NewScript(rateLimitLua)

// Limiter enforces atomic Redis token-bucket rate limits and fails open if
// Redis is unavailable.
type Limiter struct {
	rdb    *redis.Client
	prefix string
	limit  int
	period time.Duration
}

// NewLimiter creates a Limiter allowing limit requests per period.
func NewLimiter(rdb *redis.Client, prefix string, limit int, period time.Duration) *Limiter {
	return &Limiter{
		rdb:    rdb,
		prefix: prefix,
		limit:  limit,
		period: period,
	}
}

// Middleware rate-limits requests keyed by keyFn(r), failing open if Redis
// is nil or returns an error.
func (l *Limiter) Middleware(keyFn func(*http.Request) string, logger *slog.Logger) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if l == nil || l.rdb == nil || l.limit <= 0 {
				next.ServeHTTP(w, r)
				return
			}

			k := keyFn(r)
			if k == "" {
				next.ServeHTTP(w, r)
				return
			}

			ctx, cancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
			defer cancel()

			res, err := rateLimitScript.Run(ctx, l.rdb, []string{l.prefix + ":" + k}, l.limit, l.period.Milliseconds(), 1).Int64Slice()
			if err != nil || len(res) < 3 {
				if logger != nil {
					logger.WarnContext(r.Context(), "rate limiter failed open", "err", err)
				}
				next.ServeHTTP(w, r)
				return
			}

			allowed, remaining, retryAfterMs := res[0], res[1], res[2]
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(l.limit))
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(remaining, 10))

			if allowed == 0 {
				retrySec := int(math.Ceil(float64(retryAfterMs) / 1000.0))
				if retrySec < 1 {
					retrySec = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(retrySec))
				httpx.Error(w, r, httpx.NewError(http.StatusTooManyRequests, "rate_limited", "rate limit exceeded"))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// ClientIP extracts the remote client IP without port.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// UserID extracts the authenticated user's UUID string from r.Context().
func UserID(r *http.Request) string {
	uid, ok := authn.UserID(r.Context())
	if !ok {
		return ""
	}
	return uid.String()
}
