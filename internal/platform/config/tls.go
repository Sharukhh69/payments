package config

// GRPCTLSConfig holds mutual TLS configuration for gRPC servers and clients.
type GRPCTLSConfig struct {
	Enabled  bool
	CertFile string
	KeyFile  string
	CAFile   string
}

// GRPCTLS loads standard GRPC_TLS_* environment variables from e.
// When GRPC_TLS_ENABLED is true, cert, key, and CA file paths are required.
func (e *Env) GRPCTLS() GRPCTLSConfig {
	enabled := e.Bool("GRPC_TLS_ENABLED", false)
	if !enabled {
		return GRPCTLSConfig{
			Enabled:  false,
			CertFile: e.String("GRPC_TLS_CERT_FILE", ""),
			KeyFile:  e.String("GRPC_TLS_KEY_FILE", ""),
			CAFile:   e.String("GRPC_TLS_CA_FILE", ""),
		}
	}

	return GRPCTLSConfig{
		Enabled:  true,
		CertFile: e.Required("GRPC_TLS_CERT_FILE"),
		KeyFile:  e.Required("GRPC_TLS_KEY_FILE"),
		CAFile:   e.Required("GRPC_TLS_CA_FILE"),
	}
}
