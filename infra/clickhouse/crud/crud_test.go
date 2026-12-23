package crud_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	corecrud "github.com/Servora-Kit/servora/crud"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
	chcrud "github.com/Servora-Kit/servora/infra/clickhouse/crud"
)

type fakeRow struct {
	count int64
}

func (r fakeRow) Err() error { return nil }
func (r fakeRow) Scan(dest ...any) error {
	*(dest[0].(*int64)) = r.count
	return nil
}
func (r fakeRow) ScanStruct(any) error { return nil }

type mockCHExecutor struct {
	rows      []eventRow
	total     int64
	lastSQL   string
	lastArgs  []any
	countSQL  string
	countArgs []any
}

func (m *mockCHExecutor) Select(_ context.Context, dest any, query string, args ...any) error {
	m.lastSQL = query
	m.lastArgs = args
	ptr := dest.(*[]eventRow)
	*ptr = append([]eventRow(nil), m.rows...)
	return nil
}

func (m *mockCHExecutor) QueryRow(_ context.Context, query string, args ...any) driver.Row {
	m.countSQL = query
	m.countArgs = args
	return fakeRow{count: m.total}
}

type eventRow struct {
	ID          string    `ch:"id"`
	DisplayName string    `ch:"display_name"`
	Email       string    `ch:"email"`
	Nickname    *string   `ch:"nickname"`
	CreatedAt   time.Time `ch:"created_at"`
}

func TestClickHouseCRUDListAndCursorPagination(t *testing.T) {
	t.Parallel()

	plan := corecrud.MustBuildResourcePlan[*examplev1.User](examplev1.UserCRUDDescriptor())
	fields, err := chcrud.NewListFields[eventRow](
		chcrud.Bind(examplev1.UserFields.DisplayName, "display_name").Filter().Order(),
		chcrud.Bind(examplev1.UserFields.Email, "email").Filter(),
		chcrud.Bind(examplev1.UserFields.Nickname, "nickname").Filter().Order().Nullable(),
		chcrud.Bind(examplev1.UserFields.CreateTime, "created_at").Filter().Order(),
		chcrud.DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderDescending),
		chcrud.CursorKey[string]("id", corecrud.OrderDescending),
	)
	if err != nil {
		t.Fatalf("NewListFields: %v", err)
	}

	t1 := time.Date(2026, 12, 23, 12, 0, 2, 0, time.UTC)
	t2 := time.Date(2026, 12, 23, 12, 0, 1, 0, time.UTC)
	t3 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	exec := &mockCHExecutor{
		total: 3,
		rows: []eventRow{
			{ID: "e3", DisplayName: "Alice", CreatedAt: t1},
			{ID: "e2", DisplayName: "Alicia", CreatedAt: t2},
			{ID: "e1", DisplayName: "Alina", CreatedAt: t3},
		},
	}

	q1, err := plan.PrepareList(corecrud.ListInput{
		Collection:   "tenants/t1/users",
		PageSize:     2,
		Filter:       `display_name = "Ali*"`,
		IncludeTotal: true,
	})
	if err != nil {
		t.Fatalf("PrepareList p1: %v", err)
	}

	table := chcrud.TableSpec{
		Select:   "id, display_name, email, nickname, created_at",
		From:     "users FINAL",
		Settings: "do_not_merge_across_partitions_select_final = 1",
	}
	res1, err := chcrud.List(t.Context(), exec, table, q1, fields, []byte("tenant:t1"))
	if err != nil {
		t.Fatalf("List p1: %v", err)
	}
	if total, ok := res1.TotalSize(); !ok || total != 3 {
		t.Fatalf("total = (%d, %v), want (3, true)", total, ok)
	}
	if len(res1.Items()) != 2 || res1.NextPageToken() == "" {
		t.Fatalf("page1 = (%d items, token=%q)", len(res1.Items()), res1.NextPageToken())
	}
	if !strings.Contains(exec.lastSQL, "display_name LIKE ?") || !strings.Contains(exec.lastSQL, "ORDER BY created_at DESC, id DESC LIMIT ?") {
		t.Fatalf("unexpected page1 SQL: %s", exec.lastSQL)
	}
	if len(exec.lastArgs) != 2 || exec.lastArgs[0] != "Ali%" || exec.lastArgs[1] != 3 {
		t.Fatalf("unexpected page1 args: %#v", exec.lastArgs)
	}

	// Page 2 verifies keyset cursor SQL and bound args
	exec.rows = []eventRow{{ID: "e1", DisplayName: "Alina", CreatedAt: t3}}
	q2, err := plan.PrepareList(corecrud.ListInput{
		Collection: "tenants/t1/users",
		PageSize:   2,
		Filter:     `display_name = "Ali*"`,
		PageToken:  res1.NextPageToken(),
	})
	if err != nil {
		t.Fatalf("PrepareList p2: %v", err)
	}
	res2, err := chcrud.List(t.Context(), exec, table, q2, fields, []byte("tenant:t1"))
	if err != nil {
		t.Fatalf("List p2: %v", err)
	}
	if len(res2.Items()) != 1 || res2.NextPageToken() != "" {
		t.Fatalf("page2 = (%d items, token=%q)", len(res2.Items()), res2.NextPageToken())
	}
	if !strings.Contains(exec.lastSQL, "(created_at < ?) OR (created_at = ? AND id < ?)") {
		t.Fatalf("unexpected keyset SQL: %s", exec.lastSQL)
	}

	// Cross-scope token fails with INVALID_PAGE_TOKEN
	if _, err := chcrud.List(t.Context(), exec, table, q2, fields, []byte("tenant:t2")); !crudpb.IsCrudErrorReasonInvalidPageToken(err) {
		t.Fatalf("cross-scope error = %v, want INVALID_PAGE_TOKEN", err)
	}
}
