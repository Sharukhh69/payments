package httpx

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/sharukhh69/payment/internal/platform/apperr"
)

// HandlerFunc is an HTTP handler that returns an error, which ServeHTTP
// delegates to Error(w, r, err).
type HandlerFunc func(http.ResponseWriter, *http.Request) error

// ServeHTTP implements http.Handler.
func (fn HandlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := fn(w, r); err != nil {
		Error(w, r, err)
	}
}

// QueryInt parses an integer query parameter, returning def if absent/empty or
// a 422 *apperr.ValidationError if the value is not a valid integer.
func QueryInt(r *http.Request, key string, def int) (int, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		var ve apperr.ValidationError
		ve.Add(key, fmt.Sprintf("must be an integer, got %q", raw))
		return 0, ve.Err()
	}
	return v, nil
}
