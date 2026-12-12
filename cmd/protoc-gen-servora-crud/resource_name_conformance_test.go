package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	crudv1 "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
)

type resourceNameConformanceVectors struct {
	Valid []struct {
		Name   string `json:"name"`
		Tenant string `json:"tenant"`
		User   string `json:"user"`
	} `json:"valid"`
	InvalidNames []string `json:"invalidNames"`
	InvalidParts []struct {
		Tenant string `json:"tenant"`
		User   string `json:"user"`
	} `json:"invalidParts"`
}

func TestGeneratedUserNameConformance(t *testing.T) {
	t.Parallel()

	content, err := os.ReadFile(filepath.Join("..", "..", "crud", "testdata", "resource_names.json"))
	if err != nil {
		t.Fatalf("read shared resource-name vectors: %v", err)
	}
	var vectors resourceNameConformanceVectors
	if err := json.Unmarshal(content, &vectors); err != nil {
		t.Fatalf("decode shared resource-name vectors: %v", err)
	}
	for _, vector := range vectors.Valid {
		parsed, err := examplev1.ParseUserName(vector.Name)
		if err != nil {
			t.Errorf("ParseUserName(%q): %v", vector.Name, err)
			continue
		}
		if parsed.Tenant != vector.Tenant || parsed.User != vector.User {
			t.Errorf("ParseUserName(%q) = %#v", vector.Name, parsed)
		}
		formatted, err := parsed.Format()
		if err != nil || formatted != vector.Name {
			t.Errorf("Format(%#v) = %q, %v", parsed, formatted, err)
		}
		if mustFormatted := parsed.MustFormat(); mustFormatted != vector.Name {
			t.Errorf("MustFormat(%#v) = %q, want %q", parsed, mustFormatted, vector.Name)
		}
		if parsed.String() != vector.Name {
			t.Errorf("String(%#v) = %q, want %q", parsed, parsed.String(), vector.Name)
		}
		if parsed.Type() != examplev1.UserResourceType {
			t.Errorf("Type(%#v) = %q, want %q", parsed, parsed.Type(), examplev1.UserResourceType)
		}
		if parsed.Pattern() != "tenants/{tenant}/users/{user}" {
			t.Errorf("Pattern(%#v) = %q", parsed, parsed.Pattern())
		}
		wantWildcard := vector.Tenant == "-" || vector.User == "-"
		if parsed.ContainsWildcard() != wantWildcard {
			t.Errorf("ContainsWildcard(%#v) = %v, want %v", parsed, parsed.ContainsWildcard(), wantWildcard)
		}
		marshaled, err := parsed.MarshalText()
		if err != nil || string(marshaled) != vector.Name {
			t.Errorf("MarshalText(%#v) = %q, %v", parsed, marshaled, err)
		}
		var unmarshaled examplev1.UserName
		if err := unmarshaled.UnmarshalText(marshaled); err != nil || unmarshaled != parsed {
			t.Errorf("UnmarshalText(%q) = %#v, %v", marshaled, unmarshaled, err)
		}
	}
	for _, name := range vectors.InvalidNames {
		if _, err := examplev1.ParseUserName(name); !crudv1.IsCrudErrorReasonInvalidResourceName(err) {
			t.Errorf("ParseUserName(%q) error = %v, want INVALID_RESOURCE_NAME", name, err)
		}
	}
	for _, parts := range vectors.InvalidParts {
		name := examplev1.NewUserName(parts.Tenant, parts.User)
		if err := name.Validate(); !crudv1.IsCrudErrorReasonInvalidResourceName(err) {
			t.Errorf("Validate(%#v) error = %v, want INVALID_RESOURCE_NAME", name, err)
		}
		if _, err := name.Format(); !crudv1.IsCrudErrorReasonInvalidResourceName(err) {
			t.Errorf("Format(%#v) error = %v, want INVALID_RESOURCE_NAME", name, err)
		}
		assertMustFormatPanics(t, name)
	}
}

func assertMustFormatPanics(t *testing.T, name examplev1.UserName) {
	t.Helper()
	defer func() {
		recovered := recover()
		err, ok := recovered.(error)
		if !ok || !crudv1.IsCrudErrorReasonInvalidResourceName(err) {
			t.Errorf("MustFormat(%#v) panic = %v, want INVALID_RESOURCE_NAME error", name, recovered)
		}
	}()
	_ = name.MustFormat()
}
