package config_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sharukhh69/payment/internal/platform/config"
)

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestEnvDefaultsAndTrimming(t *testing.T) {
	t.Parallel()

	env := config.New(mapLookup(map[string]string{
		"STR_SET":     "  hello  ",
		"STR_EMPTY":   "   ",
		"INT_SET":     " 42 ",
		"DUR_SET":     " 5s ",
		"ONE_OF_SET":  " production ",
		"PARSED_URL":  " https://example.com/path ",
	}))

	if got := env.String("STR_SET", "def"); got != "hello" {
		t.Fatalf("String(STR_SET) = %q, want %q", got, "hello")
	}
	if got := env.String("STR_EMPTY", "def"); got != "def" {
		t.Fatalf("String(STR_EMPTY) = %q, want %q", got, "def")
	}
	if got := env.String("STR_MISSING", "def"); got != "def" {
		t.Fatalf("String(STR_MISSING) = %q, want %q", got, "def")
	}
	if got := env.Int("INT_SET", 10); got != 42 {
		t.Fatalf("Int(INT_SET) = %d, want 42", got)
	}
	if got := env.Int("INT_MISSING", 10); got != 10 {
		t.Fatalf("Int(INT_MISSING) = %d, want 10", got)
	}
	if got := env.Duration("DUR_SET", time.Second); got != 5*time.Second {
		t.Fatalf("Duration(DUR_SET) = %v, want 5s", got)
	}
	if got := env.OneOf("ONE_OF_SET", "development", "development", "production"); got != "production" {
		t.Fatalf("OneOf(ONE_OF_SET) = %q, want production", got)
	}
	u := config.Parse(env, "PARSED_URL", nil, url.Parse)
	if u == nil || u.Host != "example.com" {
		t.Fatalf("Parse(PARSED_URL) = %v, want example.com", u)
	}

	if err := env.Err(); err != nil {
		t.Fatalf("unexpected Err(): %v", err)
	}
}

func TestEnvCollectsAllErrors(t *testing.T) {
	t.Parallel()

	env := config.New(mapLookup(map[string]string{
		"REQ_EMPTY": "   ",
		"BAD_INT":   "abc",
		"BAD_DUR":   "not-a-duration",
		"BAD_ENV":   "staging",
	}))

	_ = env.Required("REQ_MISSING")
	_ = env.Required("REQ_EMPTY")
	_ = env.Int("BAD_INT", 10)
	_ = env.Duration("BAD_DUR", time.Second)
	_ = env.OneOf("BAD_ENV", "development", "development", "production")
	env.Invalid("CUSTOM_KEY", "must be positive")

	err := env.Err()
	if err == nil {
		t.Fatal("expected non-nil Err()")
	}

	msg := err.Error()
	for _, want := range []string{"REQ_MISSING", "REQ_EMPTY", "BAD_INT", "BAD_DUR", "BAD_ENV", "CUSTOM_KEY"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error message missing %q:\n%s", want, msg)
		}
	}
	if lines := strings.Split(strings.TrimSpace(msg), "\n"); len(lines) != 6 {
		t.Errorf("expected 6 error lines, got %d:\n%s", len(lines), msg)
	}
}
