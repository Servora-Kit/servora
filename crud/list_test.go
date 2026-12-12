package crud_test

import (
	"slices"
	"testing"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	"github.com/Servora-Kit/servora/crud"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
)

func TestPrepareListAppliesPageSizeSettingsAndPreservesCollection(t *testing.T) {
	t.Parallel()

	plan := crud.MustBuildResourcePlan[*examplev1.User](
		examplev1.UserCRUDDescriptor(),
		crud.WithPageSize(25, 100),
	)

	query, err := plan.PrepareList(crud.ListInput{Collection: "tenants/acme", PageSize: 0})
	if err != nil {
		t.Fatalf("PrepareList default: %v", err)
	}
	if got, want := query.PageSize(), int32(25); got != want {
		t.Fatalf("default PageSize = %d, want %d", got, want)
	}
	if got, want := query.Collection(), "tenants/acme"; got != want {
		t.Fatalf("Collection() = %q, want %q", got, want)
	}
	if got, want := query.ResourceType(), "example.servora.dev/User"; got != want {
		t.Fatalf("ResourceType() = %q, want %q", got, want)
	}

	query, err = plan.PrepareList(crud.ListInput{PageSize: 250})
	if err != nil {
		t.Fatalf("PrepareList capped: %v", err)
	}
	if got, want := query.PageSize(), int32(100); got != want {
		t.Fatalf("capped PageSize = %d, want %d", got, want)
	}

	if _, err := plan.PrepareList(crud.ListInput{PageSize: -1}); !crudpb.IsCrudErrorReasonInvalidFieldValue(err) {
		t.Fatalf("negative page size error = %v, want INVALID_FIELD_VALUE", err)
	}
	if _, err := plan.PrepareList(crud.ListInput{Skip: -1}); !crudpb.IsCrudErrorReasonInvalidFieldValue(err) {
		t.Fatalf("negative skip error = %v, want INVALID_FIELD_VALUE", err)
	}
}

func TestListResultAndMapListResult(t *testing.T) {
	t.Parallel()

	plan := userResourcePlan()
	queryWithTotal, err := plan.PrepareList(crud.ListInput{IncludeTotal: true})
	if err != nil {
		t.Fatalf("PrepareList(true): %v", err)
	}
	zero := int64(0)
	result, err := crud.NewListResult(queryWithTotal, []int{1, 2}, "next-token", &zero)
	if err != nil {
		t.Fatalf("NewListResult: %v", err)
	}
	if got, present := result.TotalSize(); !present || got != 0 {
		t.Fatalf("TotalSize() = (%d, %v), want (0, true)", got, present)
	}
	if ptr := result.TotalSizePtr(); ptr == nil || *ptr != 0 {
		t.Fatalf("TotalSizePtr() = %v, want pointer to 0", ptr)
	}
	if got, want := result.NextPageToken(), "next-token"; got != want {
		t.Fatalf("NextPageToken() = %q, want %q", got, want)
	}

	mapped := crud.MapListResult(result, []string{"u-1", "u-2"})
	if !slices.Equal(mapped.Items(), []string{"u-1", "u-2"}) {
		t.Fatalf("mapped Items() = %v", mapped.Items())
	}
	if got, present := mapped.TotalSize(); !present || got != 0 || mapped.NextPageToken() != "next-token" {
		t.Fatalf("mapped metadata mismatch: total=(%d,%v) next=%q", got, present, mapped.NextPageToken())
	}

	queryWithoutTotal, err := plan.PrepareList(crud.ListInput{IncludeTotal: false})
	if err != nil {
		t.Fatalf("PrepareList(false): %v", err)
	}
	noTotal, err := crud.NewListResult(queryWithoutTotal, []string{"one"}, "", nil)
	if err != nil {
		t.Fatalf("NewListResult(no total): %v", err)
	}
	if _, present := noTotal.TotalSize(); present || noTotal.TotalSizePtr() != nil {
		t.Fatal("TotalSize is present when include_total=false")
	}

	if _, err := crud.NewListResult(queryWithTotal, []string(nil), "", nil); err == nil {
		t.Fatal("NewListResult accepted missing total when include_total=true")
	}
	if _, err := crud.NewListResult(queryWithoutTotal, []string(nil), "", &zero); err == nil {
		t.Fatal("NewListResult accepted unexpected total when include_total=false")
	}
}
