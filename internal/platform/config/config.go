package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Env loads and validates environment variables, accumulating all missing or
// invalid errors so callers can report every configuration problem at once.
type Env struct {
	lookup func(string) (string, bool)
	errs   []error
}

// New creates an Env using the provided lookup function (e.g. os.LookupEnv).
func New(lookup func(string) (string, bool)) *Env {
	return &Env{lookup: lookup}
}

func (e *Env) get(key string) (string, bool) {
	raw, ok := e.lookup(key)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

// String returns the trimmed value of key, or def if unset/empty.
func (e *Env) String(key, def string) string {
	if v, ok := e.get(key); ok {
		return v
	}
	return def
}

// Required returns the trimmed value of key, recording an error if unset/empty.
func (e *Env) Required(key string) string {
	v, ok := e.get(key)
	if !ok {
		e.errs = append(e.errs, fmt.Errorf("%s: required environment variable is not set", key))
		return ""
	}
	return v
}

// OneOf returns the trimmed value of key if it is in allowed, def if unset/empty,
// or records an error if the value is not in allowed.
func (e *Env) OneOf(key, def string, allowed ...string) string {
	v, ok := e.get(key)
	if !ok {
		return def
	}
	if !slices.Contains(allowed, v) {
		e.Invalid(key, fmt.Sprintf("must be one of [%s], got %q", strings.Join(allowed, ", "), v))
		return def
	}
	return v
}

// Parse parses key using parseFn, returning def if unset/empty or recording an error if parsing fails.
func Parse[T any](e *Env, key string, def T, parseFn func(string) (T, error)) T {
	v, ok := e.get(key)
	if !ok {
		return def
	}
	parsed, err := parseFn(v)
	if err != nil {
		e.Invalid(key, err.Error())
		return def
	}
	return parsed
}

// Int parses key as an integer, returning def if unset/empty.
func (e *Env) Int(key string, def int) int {
	return Parse(e, key, def, strconv.Atoi)
}

// Duration parses key as a time.Duration, returning def if unset/empty.
func (e *Env) Duration(key string, def time.Duration) time.Duration {
	return Parse(e, key, def, time.ParseDuration)
}

// Invalid records a validation error for key.
func (e *Env) Invalid(key, msg string) {
	e.errs = append(e.errs, fmt.Errorf("%s: %s", key, msg))
}

// Err returns all accumulated configuration errors joined into a single error, or nil if none.
func (e *Env) Err() error {
	return errors.Join(e.errs...)
}
