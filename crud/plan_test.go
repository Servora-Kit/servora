package crud_test

import (
	"reflect"
	"slices"
	"testing"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	"github.com/Servora-Kit/servora/crud"
	"github.com/Servora-Kit/servora/crud/mapper/testdata/nestedpb"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
	annotations "google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func userResourcePlan() *crud.ResourcePlan[*examplev1.User] {
	return crud.MustBuildResourcePlan[*examplev1.User](examplev1.UserCRUDDescriptor())
}

func TestBuildResourcePlan(t *testing.T) {
	t.Parallel()

	descriptor := examplev1.UserCRUDDescriptor()
	plan := crud.MustBuildResourcePlan[*examplev1.User](descriptor)

	if got, want := plan.Descriptor().FullName(), descriptor.FullName(); got != want {
		t.Fatalf("Descriptor().FullName() = %q, want %q", got, want)
	}
	if got, want := plan.ResourceType(), "example.servora.dev/User"; got != want {
		t.Fatalf("ResourceType() = %q, want %q", got, want)
	}
	if got, want := plan.Patterns(), []string{"tenants/{tenant}/users/{user}"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Patterns() = %v, want %v", got, want)
	}
	if got, want := string(plan.Identifier().Name()), "name"; got != want {
		t.Fatalf("Identifier().Name() = %q, want %q", got, want)
	}

	assertBehavior(t, plan, "email", annotations.FieldBehavior_REQUIRED)
	assertBehavior(t, plan, "tenant_plan", annotations.FieldBehavior_IMMUTABLE)
	assertBehavior(t, plan, "temporary_password", annotations.FieldBehavior_INPUT_ONLY)
	assertBehavior(t, plan, "create_time", annotations.FieldBehavior_OUTPUT_ONLY)

	wantWritable := []string{"display_name", "email", "nickname", "temporary_password"}
	if got := plan.WritablePaths(); !reflect.DeepEqual(got, wantWritable) {
		t.Fatalf("WritablePaths() = %v, want %v", got, wantWritable)
	}

	patterns := plan.Patterns()
	patterns[0] = "mutated/{value}"
	if got := plan.Patterns()[0]; got == patterns[0] {
		t.Fatal("Patterns returned mutable plan storage")
	}

	paths := plan.WritablePaths()
	paths[0] = "mutated"
	if got := plan.WritablePaths()[0]; got == paths[0] {
		t.Fatal("WritablePaths returned mutable plan storage")
	}
}

func TestBuildResourcePlanRejectsInvalidOptions(t *testing.T) {
	t.Parallel()

	descriptor := examplev1.UserCRUDDescriptor()
	for _, opts := range [][]crud.PlanOption{
		{crud.WithPageSize(0, 100)},
		{crud.WithPageSize(50, 0)},
		{crud.WithPageSize(100, 50)},
		{crud.WithPageTokenCodec(nil)},
		{nil},
	} {
		if _, err := crud.BuildResourcePlan[*examplev1.User](descriptor, opts...); err == nil {
			t.Fatal("BuildResourcePlan accepted invalid option")
		}
	}
}

func TestPrepareCreateValidatesRequiredAndClearsSystemFields(t *testing.T) {
	t.Parallel()

	plan := userResourcePlan()
	if _, err := plan.PrepareCreate(nil); !crudpb.IsCrudErrorReasonInvalidFieldValue(err) {
		t.Fatalf("PrepareCreate nil error = %v, want INVALID_FIELD_VALUE", err)
	}
	if _, err := plan.PrepareCreate(&examplev1.User{}); !crudpb.IsCrudErrorReasonInvalidFieldValue(err) {
		t.Fatalf("PrepareCreate missing required error = %v, want INVALID_FIELD_VALUE", err)
	}
	prepared, err := plan.PrepareCreate(&examplev1.User{
		Name:              "tenants/acme/users/u-1",
		Email:             new("alice@example.com"),
		TemporaryPassword: new("secret"),
		CreateTime:        timestamppb.Now(),
	})
	if err != nil {
		t.Fatalf("PrepareCreate: %v", err)
	}
	resource := prepared.Resource()
	if resource.GetName() != "" || resource.GetCreateTime() != nil {
		t.Fatalf("system fields survived PrepareCreate: %v", resource)
	}
	if got, want := resource.GetTemporaryPassword(), "secret"; got != want {
		t.Fatalf("temporary_password = %q, want %q", got, want)
	}
}

func TestPrepareUpdateExtractsEtagChecksHasAndNormalizesMask(t *testing.T) {
	t.Parallel()

	plan := userResourcePlan()
	prepared, err := plan.PrepareUpdate(
		&examplev1.User{
			Name:        "tenants/acme/users/u-1",
			DisplayName: new("Alice"),
			Etag:        "etag-from-body",
		},
		&fieldmaskpb.FieldMask{Paths: []string{"nickname", "display_name", "create_time", "nickname"}},
		crud.WithAllowMissing(true),
	)
	if err != nil {
		t.Fatalf("PrepareUpdate: %v", err)
	}
	if got, want := prepared.WriteMask().GetPaths(), []string{"display_name", "nickname"}; !slices.Equal(got, want) {
		t.Fatalf("WriteMask paths = %v, want %v", got, want)
	}
	if !prepared.Has(examplev1.UserUpdateFields.DisplayName) || !prepared.Has(examplev1.UserUpdateFields.Nickname) {
		t.Fatal("Has returned false for selected mutable fields")
	}
	if prepared.Has(examplev1.UserUpdateFields.Email) || prepared.Has(nil) {
		t.Fatal("Has returned true for unselected or nil field")
	}
	if prepared.Resource().Nickname != nil {
		t.Fatal("absent optional nickname did not remain a Clear intent")
	}
	if !prepared.AllowMissing() || prepared.Etag() != "etag-from-body" {
		t.Fatalf("AllowMissing=%v Etag=%q", prepared.AllowMissing(), prepared.Etag())
	}

	overridden, err := plan.PrepareUpdate(
		&examplev1.User{Etag: "etag-from-body", Email: new("alice@example.com")},
		nil,
		crud.WithExpectedEtag("etag-override"),
	)
	if err != nil {
		t.Fatalf("PrepareUpdate override etag: %v", err)
	}
	if got, want := overridden.Etag(), "etag-override"; got != want {
		t.Fatalf("overridden Etag = %q, want %q", got, want)
	}
	if got, want := overridden.WriteMask().GetPaths(), []string{"email"}; !slices.Equal(got, want) {
		t.Fatalf("implicit WriteMask paths = %v, want %v", got, want)
	}
}

func TestPrepareUpdateWildcardAndInvalidMasks(t *testing.T) {
	t.Parallel()

	plan := userResourcePlan()
	wildcard, err := plan.PrepareUpdate(
		&examplev1.User{Email: new("alice@example.com"), DisplayName: new("Alice")},
		&fieldmaskpb.FieldMask{Paths: []string{"*"}},
	)
	if err != nil {
		t.Fatalf("PrepareUpdate wildcard: %v", err)
	}
	if !slices.Equal(wildcard.WriteMask().GetPaths(), plan.WritablePaths()) {
		t.Fatalf("wildcard WriteMask = %v, want %v", wildcard.WriteMask().GetPaths(), plan.WritablePaths())
	}

	for _, paths := range [][]string{
		{"missing"},
		{"*", "display_name"},
		{"displayName"},
		{" display_name"},
		{"nickname.value"},
		{""},
	} {
		_, err := plan.PrepareUpdate(&examplev1.User{}, &fieldmaskpb.FieldMask{Paths: paths})
		if !crudpb.IsCrudErrorReasonInvalidFieldMask(err) {
			t.Fatalf("PrepareUpdate(%v) error = %v, want INVALID_FIELD_MASK", paths, err)
		}
	}

	nestedPlan := crud.MustBuildResourcePlan[*nestedpb.Account](nestedpb.AccountCRUDDescriptor())
	expanded, err := nestedPlan.PrepareUpdate(
		&nestedpb.Account{Profile: &nestedpb.Profile{Nickname: new("nick")}},
		&fieldmaskpb.FieldMask{Paths: []string{"profile"}},
	)
	if err != nil {
		t.Fatalf("PrepareUpdate nested parent: %v", err)
	}
	if slices.Contains(expanded.WriteMask().GetPaths(), "profile.verified_time") || !expanded.Has(nestedpb.AccountUpdateFields.ProfileNickname) {
		t.Fatalf("nested parent expansion paths = %v", expanded.WriteMask().GetPaths())
	}
	for _, bad := range [][]string{
		{"profile", "profile.bio"},
		{"items[0]"},
		{"items.label"},
	} {
		if _, err := nestedPlan.PrepareUpdate(&nestedpb.Account{}, &fieldmaskpb.FieldMask{Paths: bad}); !crudpb.IsCrudErrorReasonInvalidFieldMask(err) {
			t.Fatalf("PrepareUpdate(%v) error = %v, want INVALID_FIELD_MASK", bad, err)
		}
	}

	// Article embeds OUTPUT_ONLY Category (which itself declares an IDENTIFIER field);
	// BuildResourcePlan must ignore nested IDENTIFIER and exclude OUTPUT_ONLY descendants from WritablePaths.
	articlePlan := crud.MustBuildResourcePlan[*nestedpb.Article](nestedpb.ArticleCRUDDescriptor())
	if slices.Contains(articlePlan.WritablePaths(), "category_detail.slug") || slices.Contains(articlePlan.WritablePaths(), "owner.display_name") {
		t.Fatalf("OUTPUT_ONLY submessage children leaked into Article WritablePaths: %v", articlePlan.WritablePaths())
	}
}

func TestPreparedUpdateValidatesImmutableDirectIntent(t *testing.T) {
	t.Parallel()

	plan := userResourcePlan()
	prepared, err := plan.PrepareUpdate(
		&examplev1.User{TenantPlan: new("enterprise")},
		&fieldmaskpb.FieldMask{Paths: []string{"tenant_plan"}},
	)
	if err != nil {
		t.Fatalf("PrepareUpdate: %v", err)
	}
	if got, want := len(prepared.ImmutableComparisons()), 1; got != want {
		t.Fatalf("immutable comparisons = %d, want %d", got, want)
	}
	if err := prepared.ValidateImmutable(&examplev1.User{TenantPlan: new("enterprise")}); err != nil {
		t.Fatalf("ValidateImmutable same value: %v", err)
	}
	if err := prepared.ValidateImmutable(&examplev1.User{TenantPlan: new("basic")}); !crudpb.IsCrudErrorReasonInvalidFieldValue(err) {
		t.Fatalf("ValidateImmutable changed value error = %v, want INVALID_FIELD_VALUE", err)
	}
	if slices.Contains(prepared.WriteMask().GetPaths(), "tenant_plan") {
		t.Fatal("immutable field leaked into mutable WriteMask")
	}
}

func TestToResponseValidatesNameClonesAndClearsInputOnly(t *testing.T) {
	t.Parallel()

	plan := userResourcePlan()
	input := &examplev1.User{
		Name:              "tenants/acme/users/u-1",
		TemporaryPassword: new("secret"),
	}
	output, err := plan.ToResponse(input)
	if err != nil {
		t.Fatalf("ToResponse: %v", err)
	}
	if output.GetTemporaryPassword() != "" {
		t.Fatal("ToResponse retained INPUT_ONLY temporary_password")
	}
	if input.GetTemporaryPassword() != "secret" {
		t.Fatal("ToResponse mutated input")
	}
	output.Name = "changed"
	if input.GetName() != "tenants/acme/users/u-1" {
		t.Fatal("ToResponse returned aliased input")
	}

	for _, name := range []string{"", "users/u-1", "tenants/acme/users"} {
		if _, err := plan.ToResponse(&examplev1.User{Name: name}); !crudpb.IsCrudErrorReasonInternal(err) {
			t.Fatalf("ToResponse(%q) error = %v, want INTERNAL", name, err)
		}
	}
	if _, err := plan.ToResponses([]*examplev1.User{{Name: "tenants/acme/users/u-1"}, nil}); !crudpb.IsCrudErrorReasonInternal(err) {
		t.Fatalf("ToResponses nil element error = %v, want INTERNAL", err)
	}
}

func assertBehavior(
	t *testing.T,
	plan *crud.ResourcePlan[*examplev1.User],
	path string,
	behavior annotations.FieldBehavior,
) {
	t.Helper()

	field, ok := plan.Field(path)
	if !ok {
		t.Fatalf("Field(%q) not found", path)
	}
	if !field.HasBehavior(behavior) {
		t.Fatalf("Field(%q) does not have behavior %s", path, behavior)
	}
}
