package config

import (
	"fmt"
	"strconv"
	"strings"
)

// Bool parses key as a boolean, returning def if unset/empty.
func (e *Env) Bool(key string, def bool) bool {
	return Parse(e, key, def, strconv.ParseBool)
}

// Float64 parses key as a float64, returning def if unset/empty.
func (e *Env) Float64(key string, def float64) float64 {
	return Parse(e, key, def, func(s string) (float64, error) {
		return strconv.ParseFloat(s, 64)
	})
}

// TelemetryConfig holds OpenTelemetry tracing configuration shared across services.
type TelemetryConfig struct {
	Enabled    bool
	Endpoint   string
	Protocol   string // "grpc" or "http/protobuf"
	Insecure   bool
	SampleRate float64
}

// Telemetry loads standard OTEL_* environment variables from e.
// Tracing defaults to enabled when OTEL_EXPORTER_OTLP_ENDPOINT is set, or
// disabled when unset unless OTEL_TRACING_ENABLED is explicitly true.
func (e *Env) Telemetry() TelemetryConfig {
	endpoint, hasEndpoint := e.get("OTEL_EXPORTER_OTLP_ENDPOINT")
	defaultEnabled := hasEndpoint
	if !hasEndpoint {
		endpoint = "localhost:4317"
	}

	enabled := e.Bool("OTEL_TRACING_ENABLED", defaultEnabled)
	protocol := strings.ToLower(e.OneOf("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc", "grpc", "http/protobuf"))
	insecure := e.Bool("OTEL_EXPORTER_OTLP_INSECURE", true)

	sampleRate := e.Float64("OTEL_TRACES_SAMPLER_ARG", 1.0)
	if sampleRate < 0 || sampleRate > 1 {
		e.Invalid("OTEL_TRACES_SAMPLER_ARG", fmt.Sprintf("must be between 0.0 and 1.0, got %v", sampleRate))
	}

	return TelemetryConfig{
		Enabled:    enabled,
		Endpoint:   endpoint,
		Protocol:   protocol,
		Insecure:   insecure,
		SampleRate: sampleRate,
	}
}
