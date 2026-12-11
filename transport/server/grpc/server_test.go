package grpc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	kgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
	"google.golang.org/protobuf/proto"
)

func TestNewServer_OptionsAndServices(t *testing.T) {
	if _, err := NewServer(); err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	if _, err := NewServer(WithConfig(nil), WithoutRateLimit(), WithMiddleware(recovery.Recovery())); err != nil {
		t.Fatalf("NewServer(options) error = %v", err)
	}

	callCount := 0
	srv, err := NewServer(WithServices(
		func(*kgrpc.Server) { callCount++ },
		func(*kgrpc.Server) { callCount++ },
	))
	if err != nil || srv == nil {
		t.Fatalf("NewServer(WithServices) = %v, %v", srv, err)
	}
	if callCount != 2 {
		t.Fatalf("registrars called = %d, want 2", callCount)
	}
}

func TestNewServer_TLSAndAdvertiseEndpoints(t *testing.T) {
	certPath, keyPath := writeSelfSignedPair(t, t.TempDir())

	srv, err := NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen: &serverv1.Server_Listen{Addr: proto.String(":0")},
		Tls:    &tlspb.TLS{Enable: true, CertPath: certPath, KeyPath: keyPath},
	}))
	if err != nil {
		t.Fatalf("NewServer(TLS) error = %v", err)
	}
	ep, err := srv.Endpoint()
	if err != nil || ep.Scheme != "grpcs" {
		t.Fatalf("TLS Endpoint = %v, %v", ep, err)
	}

	srv, err = NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen:    &serverv1.Server_Listen{Addr: proto.String("0.0.0.0:0")},
		Advertise: &serverv1.Server_Advertise{Host: "host.docker.internal"},
	}))
	if err != nil {
		t.Fatalf("NewServer(AdvertiseHost) error = %v", err)
	}
	ep, err = srv.Endpoint()
	if err != nil || ep.Host != "host.docker.internal:0" || ep.Scheme != "grpc" || ep.Query().Get("isSecure") != "false" {
		t.Fatalf("AdvertiseHost Endpoint = %v, %v", ep, err)
	}

	srv, err = NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen:    &serverv1.Server_Listen{Addr: proto.String(":0")},
		Advertise: &serverv1.Server_Advertise{Endpoint: "grpc://example.internal:18011?isSecure=false"},
	}))
	if err != nil {
		t.Fatalf("NewServer(AdvertiseEndpoint) error = %v", err)
	}
	ep, err = srv.Endpoint()
	if err != nil || ep.String() != "grpc://example.internal:18011?isSecure=false" {
		t.Fatalf("AdvertiseEndpoint = %v, %v", ep, err)
	}
}

func TestNewServer_ConfigurationErrorsReturnErrorWithoutPanic(t *testing.T) {
	if _, err := NewServer(WithConfig(&serverv1.Server_GRPC{
		Tls: &tlspb.TLS{Enable: true, CertPath: "/missing.pem", KeyPath: "/missing.key"},
	})); err == nil {
		t.Fatal("expected invalid TLS config error")
	}

	if _, err := NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen:    &serverv1.Server_Listen{Addr: proto.String("bad-addr")},
		Advertise: &serverv1.Server_Advertise{Host: "10.0.0.1"},
	})); err == nil {
		t.Fatal("expected invalid bind addr error")
	}
}

func writeSelfSignedPair(t *testing.T, dir string) (string, string) {
	t.Helper()

	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}

	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "servora.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"servora.test"},
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &privKey.PublicKey, privKey)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyDER, err := x509.MarshalECPrivateKey(privKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	certPath := filepath.Join(dir, "server-cert.pem")
	keyPath := filepath.Join(dir, "server-key.pem")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write cert file: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	return certPath, keyPath
}
