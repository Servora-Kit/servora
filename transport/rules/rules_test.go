package rules_test

import (
	"testing"

	auditpb "github.com/Servora-Kit/servora/api/go/servora/security/audit/v1"
	authnpb "github.com/Servora-Kit/servora/api/go/servora/security/authn/v1"
	authzpb "github.com/Servora-Kit/servora/api/go/servora/security/authz/v1"
	"github.com/Servora-Kit/servora/transport/rules"
)

func TestNewMergesInOrderAndSkipsNilProviders(t *testing.T) {
	t.Parallel()

	p1 := func() map[string]*authnpb.AuthnRule {
		return map[string]*authnpb.AuthnRule{
			"/svc.A/One": {Mode: authnpb.AuthnMode_AUTHN_MODE_PUBLIC},
			"/svc.A/Two": {Mode: authnpb.AuthnMode_AUTHN_MODE_PUBLIC},
		}
	}
	p2 := func() map[string]*authnpb.AuthnRule {
		return map[string]*authnpb.AuthnRule{
			"/svc.A/Two":   {Mode: authnpb.AuthnMode_AUTHN_MODE_REQUIRED},
			"/svc.B/Three": {Mode: authnpb.AuthnMode_AUTHN_MODE_REQUIRED},
		}
	}

	got := rules.New(rules.WithFuncs(p1, nil, p2))
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3", len(got))
	}
	if got["/svc.A/One"].GetMode() != authnpb.AuthnMode_AUTHN_MODE_PUBLIC {
		t.Fatalf("One mode = %v, want PUBLIC", got["/svc.A/One"].GetMode())
	}
	if got["/svc.A/Two"].GetMode() != authnpb.AuthnMode_AUTHN_MODE_REQUIRED {
		t.Fatalf("Two mode = %v, want later provider REQUIRED", got["/svc.A/Two"].GetMode())
	}
	if got["/svc.B/Three"].GetMode() != authnpb.AuthnMode_AUTHN_MODE_REQUIRED {
		t.Fatalf("Three mode = %v, want REQUIRED", got["/svc.B/Three"].GetMode())
	}
}

func TestTypeInferenceAcrossRuleFamilies(t *testing.T) {
	t.Parallel()

	authzMap := rules.New(rules.WithFuncs(func() map[string]*authzpb.AuthzRule {
		return map[string]*authzpb.AuthzRule{
			"/svc/Op": {Mode: authzpb.AuthzMode_AUTHZ_MODE_NONE},
		}
	}))
	if authzMap["/svc/Op"].GetMode() != authzpb.AuthzMode_AUTHZ_MODE_NONE {
		t.Fatalf("unexpected authz rule: %+v", authzMap["/svc/Op"])
	}

	auditMap := rules.New(rules.WithFuncs(func() map[string]*auditpb.AuditRule {
		return map[string]*auditpb.AuditRule{
			"/svc/Op": {Mode: auditpb.AuditMode_AUDIT_MODE_ENABLED},
		}
	}))
	if auditMap["/svc/Op"].GetMode() != auditpb.AuditMode_AUDIT_MODE_ENABLED {
		t.Fatalf("unexpected audit rule: %+v", auditMap["/svc/Op"])
	}
}

func TestNewPanicsOnNilOption(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil rules.Option")
		}
	}()
	_ = rules.New[*authnpb.AuthnRule](nil)
}
