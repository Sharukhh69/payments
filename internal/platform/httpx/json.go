package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

const (
	maxJSONBodyBytes = 1 << 20 // 1 MB
	maxPooledBufCap  = 64 << 10
)

var jsonBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 512))
	},
}

type decodeError struct {
	msg string
}

func (e *decodeError) Error() string {
	return e.msg
}

// WriteJSON encodes v as JSON and writes it with the given HTTP status code.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledBufCap {
			jsonBufPool.Put(buf)
		}
	}()

	if err := json.NewEncoder(buf).Encode(v); err != nil {
		return fmt.Errorf("encode json: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err := w.Write(buf.Bytes())
	return err
}

// DecodeJSON strictly decodes a single JSON object up to 1 MB from r.Body into dst.
// Unknown fields, trailing tokens, malformed JSON, and oversized bodies produce
// user-friendly errors handled by Error().
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return &decodeError{msg: "request body must not be empty"}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return maxBytesErr
		}
		return translateDecodeError(err)
	}

	// Ensure there are no trailing tokens after the JSON value.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return &decodeError{msg: "request body must contain a single JSON value"}
	}

	return nil
}

func translateDecodeError(err error) error {
	var syntaxErr *json.SyntaxError
	var unmarshalTypeErr *json.UnmarshalTypeError

	switch {
	case errors.As(err, &syntaxErr):
		return &decodeError{msg: fmt.Sprintf("malformed JSON at position %d", syntaxErr.Offset)}
	case errors.Is(err, io.ErrUnexpectedEOF):
		return &decodeError{msg: "malformed JSON: unexpected end of input"}
	case errors.As(err, &unmarshalTypeErr):
		if unmarshalTypeErr.Field != "" {
			return &decodeError{msg: fmt.Sprintf("invalid value for field %q", unmarshalTypeErr.Field)}
		}
		return &decodeError{msg: fmt.Sprintf("invalid JSON type at position %d", unmarshalTypeErr.Offset)}
	case errors.Is(err, io.EOF):
		return &decodeError{msg: "request body must not be empty"}
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		field := strings.TrimPrefix(err.Error(), "json: unknown field ")
		return &decodeError{msg: fmt.Sprintf("unknown field %s", field)}
	default:
		return &decodeError{msg: "invalid JSON request body"}
	}
}
