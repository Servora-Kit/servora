package endpoint

import (
	"testing"

	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
)

func TestResolveRegistry(t *testing.T) {
	ep, err := ResolveRegistry("grpc", "0.0.0.0:8011", true, &serverv1.Server_Advertise{
		Endpoint: "grpcs://svc.internal:8011?isSecure=true",
	})
	if err != nil || ep.String() != "grpcs://svc.internal:8011?isSecure=true" {
		t.Fatalf("explicit endpoint = %v, %v", ep, err)
	}

	ep, err = ResolveRegistry("grpc", "0.0.0.0:8011", true, &serverv1.Server_Advertise{
		Host: "192.168.1.10",
	})
	if err != nil || ep.String() != "grpcs://192.168.1.10:8011?isSecure=true" {
		t.Fatalf("host+bind = %v, %v", ep, err)
	}

	ep, err = ResolveRegistry("http", "0.0.0.0:8080", false, &serverv1.Server_Advertise{
		Host: "10.0.0.1",
	})
	if err != nil || ep.String() != "http://10.0.0.1:8080?isSecure=false" {
		t.Fatalf("http host+bind = %v, %v", ep, err)
	}

	ep, err = ResolveRegistry("grpc", "0.0.0.0:8011", false, nil)
	if err != nil || ep != nil {
		t.Fatalf("nil advertise = %v, %v", ep, err)
	}

	if _, err := ResolveRegistry("grpc", "0.0.0.0:8011", false, &serverv1.Server_Advertise{Endpoint: "://bad"}); err == nil {
		t.Fatal("expected parse error for malformed endpoint")
	}
	if _, err := ResolveRegistry("grpc", "invalid", false, &serverv1.Server_Advertise{Host: "10.0.0.1"}); err == nil {
		t.Fatal("expected error for invalid bind addr")
	}
}
