package authz_test

import (
	"errors"
	"slices"
	"testing"

	authzpb "github.com/Servora-Kit/servora/api/go/servora/security/authz/v1"
	"github.com/Servora-Kit/servora/crud/mapper/testdata/nestedpb"
	"github.com/Servora-Kit/servora/security/authz"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestResolveTargetResourceID(t *testing.T) {
	t.Parallel()

	multiVarRule := &authzpb.AuthzRule{
		Mode:         authzpb.AuthzMode_AUTHZ_MODE_REQUIRED,
		Action:       "can_edit",
		ResourceType: "project",
		Target: &authzpb.AuthzRule_ResourceName{
			ResourceName: &authzpb.ResourceNameTarget{
				Field:    "value",
				Pattern:  "projects/{project}/locations/{location}/services/{service}",
				Variable: "project",
			},
		},
	}

	t.Run("static and dynamic valid targets", func(t *testing.T) {
		t.Parallel()
		got, err := authz.ResolveTargetResourceID(&authzpb.AuthzRule{
			Target: &authzpb.AuthzRule_ResourceId{ResourceId: "default"},
		}, nil)
		if err != nil || got != "default" {
			t.Fatalf("static target = (%q, %v), want (default, nil)", got, err)
		}

		got, err = authz.ResolveTargetResourceID(&authzpb.AuthzRule{
			Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "value"},
		}, &wrapperspb.Int64Value{Value: 42})
		if err != nil || got != "42" {
			t.Fatalf("int64 field target = (%q, %v), want (42, nil)", got, err)
		}

		got, err = authz.ResolveTargetResourceID(&authzpb.AuthzRule{
			Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "value"},
		}, &wrapperspb.UInt64Value{Value: 99})
		if err != nil || got != "99" {
			t.Fatalf("uint64 field target = (%q, %v), want (99, nil)", got, err)
		}

		city := "shanghai"
		got, err = authz.ResolveTargetResourceID(&authzpb.AuthzRule{
			Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "profile.address.city"},
		}, &nestedpb.Account{Profile: &nestedpb.Profile{Address: &nestedpb.Address{City: &city}}})
		if err != nil || got != "shanghai" {
			t.Fatalf("nested field target = (%q, %v), want (shanghai, nil)", got, err)
		}

		got, err = authz.ResolveTargetResourceID(multiVarRule, &wrapperspb.StringValue{
			Value: "projects/my-proj/locations/us-east1/services/orders",
		})
		if err != nil || got != "my-proj" {
			t.Fatalf("multi-var resource_name = (%q, %v), want (my-proj, nil)", got, err)
		}

		// Non-target wildcard segment ("locations/-") is allowed for parent scope check.
		got, err = authz.ResolveTargetResourceID(&authzpb.AuthzRule{
			Target: &authzpb.AuthzRule_ResourceName{
				ResourceName: &authzpb.ResourceNameTarget{
					Field:    "value",
					Pattern:  "projects/{project}/locations/{location}",
					Variable: "project",
				},
			},
		}, &wrapperspb.StringValue{Value: "projects/my-proj/locations/-"})
		if err != nil || got != "my-proj" {
			t.Fatalf("non-target wildcard = (%q, %v), want (my-proj, nil)", got, err)
		}

		// Single-variable pattern infers omitted variable.
		got, err = authz.ResolveTargetResourceID(&authzpb.AuthzRule{
			Target: &authzpb.AuthzRule_ResourceName{
				ResourceName: &authzpb.ResourceNameTarget{
					Field:   "value",
					Pattern: "projects/{project}",
				},
			},
		}, &wrapperspb.StringValue{Value: "projects/proj-single"})
		if err != nil || got != "proj-single" {
			t.Fatalf("single-var resource_name = (%q, %v), want (proj-single, nil)", got, err)
		}
	})

	t.Run("request payload violations wrap ErrInvalidTarget", func(t *testing.T) {
		t.Parallel()
		badRequests := []struct {
			name string
			rule *authzpb.AuthzRule
			req  any
		}{
			{
				name: "non-proto request",
				rule: &authzpb.AuthzRule{Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "value"}},
				req:  "not-proto",
			},
			{
				name: "empty string field",
				rule: &authzpb.AuthzRule{Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "value"}},
				req:  &wrapperspb.StringValue{},
			},
			{
				name: "unset optional nested field",
				rule: &authzpb.AuthzRule{Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "profile.address.city"}},
				req:  &nestedpb.Account{Profile: &nestedpb.Profile{}},
			},
			{
				name: "real oneof terminal field",
				rule: &authzpb.AuthzRule{Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "number_value"}},
				req:  &structpb.Value{Kind: &structpb.Value_NumberValue{NumberValue: 1}},
			},
			{
				name: "real oneof intermediate field",
				rule: &authzpb.AuthzRule{Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "struct_value.fields"}},
				req:  &structpb.Value{Kind: &structpb.Value_StructValue{StructValue: &structpb.Struct{}}},
			},
			{
				name: "non-string resource_name field",
				rule: multiVarRule,
				req:  &wrapperspb.Int64Value{Value: 42},
			},
		}
		for _, tc := range badRequests {
			_, err := authz.ResolveTargetResourceID(tc.rule, tc.req)
			if !errors.Is(err, authz.ErrInvalidTarget) {
				t.Fatalf("%s: error = %v, want ErrInvalidTarget", tc.name, err)
			}
		}

		invalidNames := []string{
			"",
			"/projects/my-proj/locations/us-east1/services/orders",
			"projects/my-proj/locations/us-east1/services/orders/",
			"//api.servora.dev/projects/my-proj/locations/us-east1/services/orders",
			"organizations/org-1/locations/us-east1/services/orders",
			"projects/my-proj/locations/us-east1",
			"projects/my-proj/locations/us-east1/services/orders/extra",
			"projects//locations/us-east1/services/orders",
			"projects/{project}/locations/us-east1/services/orders",
			"projects/-/locations/us-east1/services/orders",
		}
		for _, val := range invalidNames {
			_, err := authz.ResolveTargetResourceID(multiVarRule, &wrapperspb.StringValue{Value: val})
			if !errors.Is(err, authz.ErrInvalidTarget) {
				t.Fatalf("resource_name %q: error = %v, want ErrInvalidTarget", val, err)
			}
		}
	})

	t.Run("misconfigured rule definitions return plain error without ErrInvalidTarget", func(t *testing.T) {
		t.Parallel()
		badRules := []*authzpb.AuthzRule{
			nil,
			{},
			{Target: &authzpb.AuthzRule_ResourceId{ResourceId: " default "}},
			{Target: &authzpb.AuthzRule_ResourceIdField{ResourceIdField: ""}},
			{Target: &authzpb.AuthzRule_ResourceName{}},
			{
				Target: &authzpb.AuthzRule_ResourceName{
					ResourceName: &authzpb.ResourceNameTarget{
						Field:   "value",
						Pattern: "projects/{project}/locations/{location}",
					},
				},
			},
		}
		for i, r := range badRules {
			_, err := authz.ResolveTargetResourceID(r, &wrapperspb.StringValue{Value: "projects/p1/locations/us"})
			if err == nil || errors.Is(err, authz.ErrInvalidTarget) {
				t.Fatalf("badRules[%d]: error = %v, want non-ErrInvalidTarget error", i, err)
			}
		}
	})
}

func TestClassifyStaticOperations(t *testing.T) {
	t.Parallel()

	rules := map[string]*authzpb.AuthzRule{
		"/svc/Public": {Mode: authzpb.AuthzMode_AUTHZ_MODE_NONE},
		"/svc/ListA": {
			Mode:         authzpb.AuthzMode_AUTHZ_MODE_REQUIRED,
			Action:       "can_read",
			ResourceType: "platform",
			Target:       &authzpb.AuthzRule_ResourceId{ResourceId: "default"},
		},
		"/svc/GetA": {
			Mode:         authzpb.AuthzMode_AUTHZ_MODE_REQUIRED,
			Action:       "can_read",
			ResourceType: "platform",
			Target:       &authzpb.AuthzRule_ResourceId{ResourceId: "default"},
		},
		"/svc/DeleteA": {
			Mode:         authzpb.AuthzMode_AUTHZ_MODE_REQUIRED,
			Action:       "can_write",
			ResourceType: "platform",
			Target:       &authzpb.AuthzRule_ResourceId{ResourceId: "default"},
		},
		"/svc/ByField": {
			Mode:         authzpb.AuthzMode_AUTHZ_MODE_REQUIRED,
			Action:       "reader",
			ResourceType: "doc",
			Target:       &authzpb.AuthzRule_ResourceIdField{ResourceIdField: "id"},
		},
		"/svc/ByName": {
			Mode:         authzpb.AuthzMode_AUTHZ_MODE_REQUIRED,
			Action:       "can_view",
			ResourceType: "project",
			Target: &authzpb.AuthzRule_ResourceName{
				ResourceName: &authzpb.ResourceNameTarget{
					Field:    "name",
					Pattern:  "projects/{project}/locations/{location}",
					Variable: "project",
				},
			},
		},
		"/svc/BadName": {
			Mode:         authzpb.AuthzMode_AUTHZ_MODE_REQUIRED,
			Action:       "can_view",
			ResourceType: "project",
			Target: &authzpb.AuthzRule_ResourceName{
				ResourceName: &authzpb.ResourceNameTarget{
					Field:   "name",
					Pattern: "projects/{project}/locations/{location}",
				},
			},
		},
	}

	ops := []string{
		"/svc/Public",
		"/svc/ListA",
		"/svc/GetA",
		"/svc/DeleteA",
		"/svc/ByField",
		"/svc/ByName",
		"/svc/BadName",
		"/svc/Unconfigured",
	}
	decided, pending, pendingIndex := authz.ClassifyStaticOperations(rules, ops)

	wantPending := []authz.TargetTuple{
		{Action: "can_read", ResourceType: "platform", ResourceID: "default"},
		{Action: "can_write", ResourceType: "platform", ResourceID: "default"},
	}
	if !slices.Equal(pending, wantPending) {
		t.Fatalf("pending = %+v, want %+v", pending, wantPending)
	}
	if pendingIndex["/svc/ListA"] != 0 || pendingIndex["/svc/GetA"] != 0 || pendingIndex["/svc/DeleteA"] != 1 {
		t.Fatalf("pendingIndex = %v", pendingIndex)
	}

	wantDecided := map[string]bool{
		"/svc/Public":       true,
		"/svc/ByField":      true,
		"/svc/ByName":       true,
		"/svc/BadName":      false,
		"/svc/Unconfigured": false,
	}
	for op, want := range wantDecided {
		if got, exists := decided[op]; !exists || got != want {
			t.Fatalf("decided[%q] = (%v, %v), want (%v, true)", op, got, exists, want)
		}
	}
}
