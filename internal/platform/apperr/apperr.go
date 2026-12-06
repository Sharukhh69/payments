package apperr

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	// ErrNotFound indicates the requested resource does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict indicates a state or uniqueness conflict.
	ErrConflict = errors.New("conflict")
	// ErrUnauthenticated indicates missing or invalid authentication credentials.
	ErrUnauthenticated = errors.New("unauthenticated")
)

// RuleError represents a business rule violation on a syntactically valid request.
type RuleError struct {
	Code    string
	Message string
}

// NewRule constructs a RuleError with a machine-readable code and message.
func NewRule(code, message string) *RuleError {
	return &RuleError{Code: code, Message: message}
}

func (r *RuleError) Error() string {
	return r.Message
}

// FieldError describes a single validation failure on a named field.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ValidationError collects per-field validation errors.
type ValidationError struct {
	fields []FieldError
}

// Add records a validation error for field.
func (v *ValidationError) Add(field, msg string) {
	v.fields = append(v.fields, FieldError{Field: field, Message: msg})
}

// Err returns nil (untyped) if no validation errors were recorded, or v otherwise.
func (v *ValidationError) Err() error {
	if v == nil || len(v.fields) == 0 {
		return nil
	}
	return v
}

// Fields returns a deterministically sorted copy of the recorded field errors.
func (v *ValidationError) Fields() []FieldError {
	if v == nil || len(v.fields) == 0 {
		return nil
	}
	out := slices.Clone(v.fields)
	slices.SortFunc(out, func(a, b FieldError) int {
		if c := cmp.Compare(a.Field, b.Field); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
	return out
}

// Error implements the error interface with deterministic field ordering.
func (v *ValidationError) Error() string {
	sorted := v.Fields()
	if len(sorted) == 0 {
		return "validation failed"
	}
	parts := make([]string, len(sorted))
	for i, f := range sorted {
		parts[i] = fmt.Sprintf("%s: %s", f.Field, f.Message)
	}
	return "validation failed: " + strings.Join(parts, "; ")
}
