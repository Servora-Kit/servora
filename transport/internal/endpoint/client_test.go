package endpoint

import (
	"testing"
	"time"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	tlspb "github.com/Servora-Kit/servora/api/gen/go/servora/security/tls/v1"
	"google.golang.org/protobuf/types/known/durationpb"
)

func TestIndexByProtocol_ValidationAndFiltering(t *testing.T) {
	clientCfg := &corev1.Data_Client{
		Services: []*corev1.Data_Client_Service{
			nil,
			{
				Name: " user ",
				Endpoints: []*corev1.Data_Client_Endpoint{
					nil,
					{Protocol: "grpc", Endpoint: "grpc://first"},
					{Protocol: "http", Endpoint: "http://user"},
				},
			},
			{
				Name: "auth",
				Endpoints: []*corev1.Data_Client_Endpoint{
					{Protocol: "grpc", Endpoint: "grpc://auth"},
				},
			},
		},
	}

	index, err := IndexByProtocol(clientCfg, "grpc")
	if err != nil {
		t.Fatalf("IndexByProtocol: %v", err)
	}
	if len(index) != 2 || index["user"].GetEndpoint() != "grpc://first" || index["auth"].GetEndpoint() != "grpc://auth" {
		t.Fatalf("unexpected index: %#v", index)
	}

	if got, err := IndexByProtocol(nil, "grpc"); err != nil || got != nil {
		t.Fatalf("expected nil for nil config, got %#v, %v", got, err)
	}

	errCases := []struct {
		name     string
		cfg      *corev1.Data_Client
		protocol string
	}{
		{
			name:     "empty protocol with services",
			cfg:      clientCfg,
			protocol: " ",
		},
		{
			name: "empty service name",
			cfg: &corev1.Data_Client{
				Services: []*corev1.Data_Client_Service{{Name: " "}},
			},
			protocol: "grpc",
		},
		{
			name: "empty endpoint protocol",
			cfg: &corev1.Data_Client{
				Services: []*corev1.Data_Client_Service{
					{Name: "user", Endpoints: []*corev1.Data_Client_Endpoint{{Protocol: ""}}},
				},
			},
			protocol: "grpc",
		},
		{
			name: "duplicate service protocol",
			cfg: &corev1.Data_Client{
				Services: []*corev1.Data_Client_Service{
					{
						Name: "user",
						Endpoints: []*corev1.Data_Client_Endpoint{
							{Protocol: "grpc", Endpoint: "127.0.0.1:9001"},
							{Protocol: "grpc", Endpoint: "127.0.0.1:9002"},
						},
					},
				},
			},
			protocol: "grpc",
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := IndexByProtocol(tc.cfg, tc.protocol); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestResolveClient_ConfiguredAndFallbackRules(t *testing.T) {
	index := map[string]*corev1.Data_Client_Endpoint{
		"iam.service": {
			Protocol: "grpc",
			Endpoint: "dns:///iam.internal:10001",
			Timeout:  durationpb.New(12 * time.Second),
			Tls:      &tlspb.TLS{Enable: true},
		},
		"bad-tls.service": {
			Protocol: "grpc",
			Tls:      &tlspb.TLS{Enable: true, CertPath: "/missing-cert.pem"},
		},
	}

	configured, err := ResolveClient(index, "grpc", "iam.service")
	if err != nil {
		t.Fatalf("ResolveClient configured: %v", err)
	}
	if configured.Endpoint != "dns:///iam.internal:10001" || configured.Timeout != 12*time.Second || configured.TLSConfig == nil || configured.UseDiscovery {
		t.Fatalf("unexpected configured result: %+v", configured)
	}

	svcFallback, err := ResolveClient(index, "grpc", "audit.service")
	if err != nil {
		t.Fatalf("ResolveClient service fallback: %v", err)
	}
	if svcFallback.Endpoint != "discovery:///audit.service" || svcFallback.Timeout != 5*time.Second || !svcFallback.UseDiscovery {
		t.Fatalf("unexpected service fallback: %+v", svcFallback)
	}

	hostPortDirect, err := ResolveClient(nil, "grpc", "127.0.0.1:10001")
	if err != nil {
		t.Fatalf("ResolveClient host:port: %v", err)
	}
	if hostPortDirect.Endpoint != "127.0.0.1:10001" || hostPortDirect.UseDiscovery {
		t.Fatalf("unexpected grpc direct host:port: %+v", hostPortDirect)
	}

	httpURLDirect, err := ResolveClient(nil, "http", "https://api.example.com")
	if err != nil {
		t.Fatalf("ResolveClient http URL: %v", err)
	}
	if httpURLDirect.Endpoint != "https://api.example.com" || httpURLDirect.UseDiscovery {
		t.Fatalf("unexpected http direct URL: %+v", httpURLDirect)
	}

	if _, err := ResolveClient(index, "grpc", "bad-tls.service"); err == nil {
		t.Fatal("expected invalid TLS config to return error")
	}
}
