package slice_test

import (
	"testing"
	"time"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	corecrud "github.com/Servora-Kit/servora/crud"
	"github.com/Servora-Kit/servora/crud/mapper/testdata/nestedpb"
	slicecrud "github.com/Servora-Kit/servora/crud/slice"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
)

type sampleUser struct {
	ID          string
	DisplayName string
	Email       string
	Nickname    *string
	CreatedAt   time.Time
}

func TestSliceListFilterSortCursorAndFingerprint(t *testing.T) {
	t.Parallel()

	plan := corecrud.MustBuildResourcePlan[*examplev1.User](examplev1.UserCRUDDescriptor())
	fields, err := slicecrud.NewListFields[sampleUser](
		slicecrud.Bind(examplev1.UserFields.DisplayName, func(u sampleUser) string { return u.DisplayName }).Filter().Order(),
		slicecrud.Bind(examplev1.UserFields.Email, func(u sampleUser) string { return u.Email }).Filter().Order(),
		slicecrud.Bind(examplev1.UserFields.Nickname, func(u sampleUser) *string { return u.Nickname }).Filter().Order(),
		slicecrud.Bind(examplev1.UserFields.CreateTime, func(u sampleUser) time.Time { return u.CreatedAt }).Filter().Order(),
		slicecrud.DefaultOrder[sampleUser](examplev1.UserFields.CreateTime, corecrud.OrderDescending),
		slicecrud.CursorKey("id", corecrud.OrderAscending, func(u sampleUser) string { return u.ID }),
	)
	if err != nil {
		t.Fatalf("NewListFields: %v", err)
	}

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	items := []sampleUser{
		{ID: "u-3", DisplayName: "Charlie", Email: "charlie@example.com", Nickname: nil, CreatedAt: t0.Add(2 * time.Minute)},
		{ID: "u-1", DisplayName: "Alice", Email: "alice@example.com", Nickname: new("ali"), CreatedAt: t0.Add(2 * time.Minute)},
		{ID: "u-2", DisplayName: "Bob", Email: "bob@example.com", Nickname: new("bobby"), CreatedAt: t0.Add(1 * time.Minute)},
		{ID: "u-4", DisplayName: "Alicia", Email: "alicia@corp.dev", Nickname: new("lia"), CreatedAt: t0},
	}
	origFirst := items[0].ID

	// Page 1 with default order (create_time desc, id asc), page_size=2, include_total=true
	q1, err := plan.PrepareList(corecrud.ListInput{
		Collection:   "tenants/t1/users",
		PageSize:     2,
		IncludeTotal: true,
	})
	if err != nil {
		t.Fatalf("PrepareList p1: %v", err)
	}
	res1, err := slicecrud.List(items, q1, fields, []byte("scope:t1"))
	if err != nil {
		t.Fatalf("List p1: %v", err)
	}
	if items[0].ID != origFirst {
		t.Fatal("List mutated caller slice")
	}
	if total, ok := res1.TotalSize(); !ok || total != 4 {
		t.Fatalf("total = (%d, %v), want (4, true)", total, ok)
	}
	if got := res1.Items(); len(got) != 2 || got[0].ID != "u-1" || got[1].ID != "u-3" {
		t.Fatalf("page1 items = %+v, want [u-1, u-3]", got)
	}
	if res1.NextPageToken() == "" {
		t.Fatal("page1 next_page_token is empty")
	}

	// Page 2 using cursor token
	q2, err := plan.PrepareList(corecrud.ListInput{
		Collection: "tenants/t1/users",
		PageSize:   2,
		PageToken:  res1.NextPageToken(),
	})
	if err != nil {
		t.Fatalf("PrepareList p2: %v", err)
	}
	res2, err := slicecrud.List(items, q2, fields, []byte("scope:t1"))
	if err != nil {
		t.Fatalf("List p2: %v", err)
	}
	if got := res2.Items(); len(got) != 2 || got[0].ID != "u-2" || got[1].ID != "u-4" || res2.NextPageToken() != "" {
		t.Fatalf("page2 = (%+v, token=%q), want [u-2, u-4], empty token", got, res2.NextPageToken())
	}

	// Reusing page token across scopes must fail with INVALID_PAGE_TOKEN
	if _, err := slicecrud.List(items, q2, fields, []byte("scope:t2")); !crudpb.IsCrudErrorReasonInvalidPageToken(err) {
		t.Fatalf("cross-scope token error = %v, want INVALID_PAGE_TOKEN", err)
	}

	// Wildcard contains + OR filter
	qFilter, err := plan.PrepareList(corecrud.ListInput{
		Collection:   "tenants/t1/users",
		Filter:       `display_name = "Ali*" OR nickname = null`,
		OrderBy:      "nickname asc",
		IncludeTotal: true,
	})
	if err != nil {
		t.Fatalf("PrepareList filter: %v", err)
	}
	resFilter, err := slicecrud.List(items, qFilter, fields, []byte("scope:t1"))
	if err != nil {
		t.Fatalf("List filter: %v", err)
	}
	// Expected: u-1 (ali), u-4 (lia), u-3 (NULLS LAST)
	gotF := resFilter.Items()
	if len(gotF) != 3 || gotF[0].ID != "u-1" || gotF[1].ID != "u-4" || gotF[2].ID != "u-3" {
		t.Fatalf("filtered NULLS LAST order = %+v, want [u-1, u-4, u-3]", gotF)
	}

	// DESC also keeps NULLS LAST and keyset paginates across NULL boundary cleanly
	qDesc, err := plan.PrepareList(corecrud.ListInput{
		Collection: "tenants/t1/users",
		OrderBy:    "nickname desc",
		PageSize:   2,
	})
	if err != nil {
		t.Fatalf("PrepareList desc: %v", err)
	}
	resDesc1, err := slicecrud.List(items, qDesc, fields, nil)
	if err != nil {
		t.Fatalf("List desc1: %v", err)
	}
	// Order: u-4 (lia), u-2 (bobby), u-1 (ali), u-3 (nil)
	if got := resDesc1.Items(); len(got) != 2 || got[0].ID != "u-4" || got[1].ID != "u-2" {
		t.Fatalf("desc1 = %+v, want [u-4, u-2]", got)
	}
	qDesc2, err := plan.PrepareList(corecrud.ListInput{
		Collection: "tenants/t1/users",
		OrderBy:    "nickname desc",
		PageSize:   2,
		PageToken:  resDesc1.NextPageToken(),
	})
	if err != nil {
		t.Fatalf("PrepareList desc2: %v", err)
	}
	resDesc2, err := slicecrud.List(items, qDesc2, fields, nil)
	if err != nil {
		t.Fatalf("List desc2: %v", err)
	}
	if got := resDesc2.Items(); len(got) != 2 || got[0].ID != "u-1" || got[1].ID != "u-3" || resDesc2.NextPageToken() != "" {
		t.Fatalf("desc2 = %+v, want [u-1, u-3]", got)
	}
}

func TestSliceListRepeatedContainsAndEnum(t *testing.T) {
	t.Parallel()

	type accountItem struct {
		ID   string
		Tags []string
	}
	accountPlan := corecrud.MustBuildResourcePlan[*nestedpb.Account](nestedpb.AccountCRUDDescriptor())
	accountFields, err := slicecrud.NewListFields[accountItem](
		slicecrud.Bind(nestedpb.AccountFields.ProfileTags, func(a accountItem) []string { return a.Tags }).Filter(),
		slicecrud.CursorKey("id", corecrud.OrderAscending, func(a accountItem) string { return a.ID }),
	)
	if err != nil {
		t.Fatalf("NewListFields account: %v", err)
	}
	q, err := accountPlan.PrepareList(corecrud.ListInput{Filter: `profile.tags:"go"`})
	if err != nil {
		t.Fatalf("PrepareList contains: %v", err)
	}
	res, err := slicecrud.List([]accountItem{
		{ID: "a1", Tags: []string{"rust", "zig"}},
		{ID: "a2", Tags: []string{"go", "k8s"}},
	}, q, accountFields, nil)
	if err != nil {
		t.Fatalf("List contains: %v", err)
	}
	if got := res.Items(); len(got) != 1 || got[0].ID != "a2" {
		t.Fatalf("contains result = %+v, want [a2]", got)
	}

	type clientItem struct {
		ID     string
		Status string
	}
	clientPlan := corecrud.MustBuildResourcePlan[*nestedpb.ClientFixture](nestedpb.ClientFixtureCRUDDescriptor())
	toStorage := func(s nestedpb.AccountStatus) (string, error) {
		switch s {
		case nestedpb.AccountStatus_ACCOUNT_STATUS_ACTIVE:
			return "active", nil
		case nestedpb.AccountStatus_ACCOUNT_STATUS_DISABLED:
			return "disabled", nil
		default:
			return "", nil
		}
	}
	fromStorage := func(raw string) (nestedpb.AccountStatus, error) {
		switch raw {
		case "active":
			return nestedpb.AccountStatus_ACCOUNT_STATUS_ACTIVE, nil
		case "disabled":
			return nestedpb.AccountStatus_ACCOUNT_STATUS_DISABLED, nil
		default:
			return nestedpb.AccountStatus_ACCOUNT_STATUS_UNSPECIFIED, nil
		}
	}
	clientFields, err := slicecrud.NewListFields[clientItem](
		slicecrud.BindEnum(nestedpb.ClientFixtureFields.Status, func(c clientItem) string { return c.Status }, toStorage, fromStorage).Filter().Order(),
		slicecrud.CursorKey("id", corecrud.OrderAscending, func(c clientItem) string { return c.ID }),
	)
	if err != nil {
		t.Fatalf("NewListFields client: %v", err)
	}
	cq, err := clientPlan.PrepareList(corecrud.ListInput{Filter: `status = ACCOUNT_STATUS_ACTIVE`})
	if err != nil {
		t.Fatalf("PrepareList enum: %v", err)
	}
	cres, err := slicecrud.List([]clientItem{
		{ID: "c1", Status: "disabled"},
		{ID: "c2", Status: "active"},
	}, cq, clientFields, nil)
	if err != nil {
		t.Fatalf("List enum: %v", err)
	}
	if got := cres.Items(); len(got) != 1 || got[0].ID != "c2" {
		t.Fatalf("enum result = %+v, want [c2]", got)
	}
}
