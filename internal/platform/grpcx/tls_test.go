package grpcx_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/sharukhh69/payment/internal/platform/grpcx"
)

type certBundle struct {
	caFile     string
	serverCert string
	serverKey  string
	clientCert string
	clientKey  string
	rogueCert  string
	rogueKey   string
	expCert    string
	expKey     string
}

func generateTestCerts(t *testing.T) certBundle {
	t.Helper()
	dir := t.TempDir()

	caKey, caCert, caPEM := createCA(t, "test-ca")
	caFile := writeFile(t, dir, "ca.crt", caPEM)

	srvCertPEM, srvKeyPEM := createLeaf(t, "localhost", caCert, caKey, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	cliCertPEM, cliKeyPEM := createLeaf(t, "client", caCert, caKey, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	expCertPEM, expKeyPEM := createLeaf(t, "expired", caCert, caKey, time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour))

	rogueCAKey, rogueCACert, _ := createCA(t, "rogue-ca")
	rogueCertPEM, rogueKeyPEM := createLeaf(t, "rogue-client", rogueCACert, rogueCAKey, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))

	return certBundle{
		caFile:     caFile,
		serverCert: writeFile(t, dir, "server.crt", srvCertPEM),
		serverKey:  writeFile(t, dir, "server.key", srvKeyPEM),
		clientCert: writeFile(t, dir, "client.crt", cliCertPEM),
		clientKey:  writeFile(t, dir, "client.key", cliKeyPEM),
		rogueCert:  writeFile(t, dir, "rogue.crt", rogueCertPEM),
		rogueKey:   writeFile(t, dir, "rogue.key", rogueKeyPEM),
		expCert:    writeFile(t, dir, "expired.crt", expCertPEM),
		expKey:     writeFile(t, dir, "expired.key", expKeyPEM),
	}
}

func createCA(t *testing.T, cn string) (*ecdsa.PrivateKey, *x509.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return key, cert, pemBytes
}

func createLeaf(t *testing.T, cn string, ca *x509.Certificate, caKey *ecdsa.PrivateKey, notBefore, notAfter time.Time) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal leaf key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func writeFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func TestGRPCMutualTLS(t *testing.T) {
	bundle := generateTestCerts(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	srvOpt, err := grpcx.ServerTLSOption(grpcx.TLSOptions{
		Enabled:  true,
		CertFile: bundle.serverCert,
		KeyFile:  bundle.serverKey,
		CAFile:   bundle.caFile,
	})
	if err != nil {
		t.Fatalf("ServerTLSOption: %v", err)
	}

	srv := grpcx.NewServerWithOptions(logger, []grpc.ServerOption{srvOpt})
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(srv, hs)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	addr := lis.Addr().String()

	// 1. Happy path: valid client cert signed by CA succeeds.
	validOpt, err := grpcx.ClientTLSOption(grpcx.TLSOptions{
		Enabled:  true,
		CertFile: bundle.clientCert,
		KeyFile:  bundle.clientKey,
		CAFile:   bundle.caFile,
	})
	if err != nil {
		t.Fatalf("ClientTLSOption(valid): %v", err)
	}
	validConn, err := grpc.NewClient(addr, validOpt)
	if err != nil {
		t.Fatalf("NewClient(valid): %v", err)
	}
	defer validConn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := healthpb.NewHealthClient(validConn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("mTLS Health.Check failed: %v", err)
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("unexpected health status: %v", resp.GetStatus())
	}

	// 2. Rejection: insecure plaintext client.
	insecConn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("NewClient(insecure): %v", err)
	}
	defer insecConn.Close()
	if _, err := healthpb.NewHealthClient(insecConn).Check(ctx, &healthpb.HealthCheckRequest{}); err == nil {
		t.Fatal("expected insecure client to be rejected by mTLS server")
	}

	// 3. Rejection: TLS client without client certificate.
	caPEM, _ := os.ReadFile(bundle.caFile)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	noClientCertConn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS13,
	})))
	if err != nil {
		t.Fatalf("NewClient(no-cert): %v", err)
	}
	defer noClientCertConn.Close()
	if _, err := healthpb.NewHealthClient(noClientCertConn).Check(ctx, &healthpb.HealthCheckRequest{}); err == nil {
		t.Fatal("expected client without certificate to be rejected by mTLS server")
	}

	// 4. Rejection: client cert signed by untrusted CA.
	rogueOpt, err := grpcx.ClientTLSOption(grpcx.TLSOptions{
		Enabled:  true,
		CertFile: bundle.rogueCert,
		KeyFile:  bundle.rogueKey,
		CAFile:   bundle.caFile,
	})
	if err != nil {
		t.Fatalf("ClientTLSOption(rogue): %v", err)
	}
	rogueConn, err := grpc.NewClient(addr, rogueOpt)
	if err != nil {
		t.Fatalf("NewClient(rogue): %v", err)
	}
	defer rogueConn.Close()
	if _, err := healthpb.NewHealthClient(rogueConn).Check(ctx, &healthpb.HealthCheckRequest{}); err == nil {
		t.Fatal("expected untrusted CA client cert to be rejected by mTLS server")
	}

	// 5. Rejection: expired client cert.
	expOpt, err := grpcx.ClientTLSOption(grpcx.TLSOptions{
		Enabled:  true,
		CertFile: bundle.expCert,
		KeyFile:  bundle.expKey,
		CAFile:   bundle.caFile,
	})
	if err != nil {
		t.Fatalf("ClientTLSOption(expired): %v", err)
	}
	expConn, err := grpc.NewClient(addr, expOpt)
	if err != nil {
		t.Fatalf("NewClient(expired): %v", err)
	}
	defer expConn.Close()
	if _, err := healthpb.NewHealthClient(expConn).Check(ctx, &healthpb.HealthCheckRequest{}); err == nil {
		t.Fatal("expected expired client cert to be rejected by mTLS server")
	}

	// 6. Fail-fast on missing cert files.
	if _, err := grpcx.ServerTLSOption(grpcx.TLSOptions{
		Enabled:  true,
		CertFile: "/nonexistent/cert.pem",
		KeyFile:  bundle.serverKey,
		CAFile:   bundle.caFile,
	}); err == nil {
		t.Fatal("expected error for missing server cert file")
	}
}
