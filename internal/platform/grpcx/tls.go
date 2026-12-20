package grpcx

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// TLSOptions configures mutual TLS for gRPC servers and clients.
type TLSOptions struct {
	Enabled    bool
	CertFile   string
	KeyFile    string
	CAFile     string
	ServerName string // optional TLS server name override for clients
}

// ServerTLSConfig builds a *tls.Config enforcing TLS 1.3+ and mutual client
// certificate verification against CAFile.
func ServerTLSConfig(opts TLSOptions) (*tls.Config, error) {
	cert, caPool, err := loadCertAndCA(opts)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	}, nil
}

// ClientTLSConfig builds a *tls.Config enforcing TLS 1.3+, verifying the server
// against CAFile, and presenting the client certificate.
func ClientTLSConfig(opts TLSOptions) (*tls.Config, error) {
	cert, caPool, err := loadCertAndCA(opts)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      caPool,
		ServerName:   opts.ServerName,
		MinVersion:   tls.VersionTLS13,
	}, nil
}

// ServerTLSOption returns a grpc.ServerOption enabling mTLS when opts.Enabled is
// true, or nil when TLS is disabled.
func ServerTLSOption(opts TLSOptions) (grpc.ServerOption, error) {
	if !opts.Enabled {
		return nil, nil
	}
	cfg, err := ServerTLSConfig(opts)
	if err != nil {
		return nil, fmt.Errorf("grpc server mTLS config: %w", err)
	}
	return grpc.Creds(credentials.NewTLS(cfg)), nil
}

// ClientTLSOption returns a grpc.DialOption enabling mTLS when opts.Enabled is
// true, or insecure transport credentials when explicitly disabled.
func ClientTLSOption(opts TLSOptions) (grpc.DialOption, error) {
	if !opts.Enabled {
		return grpc.WithTransportCredentials(insecure.NewCredentials()), nil
	}
	cfg, err := ClientTLSConfig(opts)
	if err != nil {
		return nil, fmt.Errorf("grpc client mTLS config: %w", err)
	}
	return grpc.WithTransportCredentials(credentials.NewTLS(cfg)), nil
}

func loadCertAndCA(opts TLSOptions) (tls.Certificate, *x509.CertPool, error) {
	if opts.CertFile == "" || opts.KeyFile == "" || opts.CAFile == "" {
		return tls.Certificate{}, nil, fmt.Errorf("cert_file, key_file, and ca_file are required when mTLS is enabled")
	}

	cert, err := tls.LoadX509KeyPair(opts.CertFile, opts.KeyFile)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("load keypair (%s, %s): %w", opts.CertFile, opts.KeyFile, err)
	}

	caPEM, err := os.ReadFile(opts.CAFile)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("read CA file %s: %w", opts.CAFile, err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return tls.Certificate{}, nil, fmt.Errorf("parse CA certificate from %s: no valid certificates found", opts.CAFile)
	}

	return cert, caPool, nil
}
