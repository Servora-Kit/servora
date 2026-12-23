package crud_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	corecrud "github.com/Servora-Kit/servora/crud"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
	gormcrud "github.com/Servora-Kit/servora/infra/gorm/crud"
	_ "github.com/mattn/go-sqlite3"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/migrator"
	"gorm.io/gorm/schema"
)

// minimalSQLiteDialector wraps a *sql.DB opened with mattn/go-sqlite3 so gorm/crud
// executes live SQLite queries without requiring an external gorm driver module.
type minimalSQLiteDialector struct {
	conn *sql.DB
}

func (minimalSQLiteDialector) Name() string { return "sqlite" }

func (d minimalSQLiteDialector) Initialize(db *gorm.DB) error {
	db.ConnPool = d.conn
	callbacks.RegisterDefaultCallbacks(db, &callbacks.Config{})
	return nil
}

func (minimalSQLiteDialector) Migrator(db *gorm.DB) gorm.Migrator {
	return migrator.Migrator{Config: migrator.Config{DB: db}}
}

func (minimalSQLiteDialector) DataTypeOf(field *schema.Field) string {
	switch field.DataType {
	case schema.Bool:
		return "numeric"
	case schema.Int, schema.Uint:
		return "integer"
	case schema.Float:
		return "real"
	case schema.String:
		return "text"
	case schema.Time:
		return "datetime"
	case schema.Bytes:
		return "blob"
	default:
		return string(field.DataType)
	}
}

func (minimalSQLiteDialector) DefaultValueOf(*schema.Field) clause.Expression {
	return clause.Expr{SQL: "DEFAULT"}
}

func (minimalSQLiteDialector) BindVarTo(writer clause.Writer, _ *gorm.Statement, _ any) {
	_ = writer.WriteByte('?')
}

func (minimalSQLiteDialector) QuoteTo(writer clause.Writer, str string) {
	_ = writer.WriteByte('`')
	_, _ = writer.WriteString(str)
	_ = writer.WriteByte('`')
}

func (minimalSQLiteDialector) Explain(sqlStr string, vars ...any) string {
	return fmt.Sprintf("%s %v", sqlStr, vars)
}

type userModel struct {
	ID          string    `gorm:"column:id;primaryKey"`
	DisplayName string    `gorm:"column:display_name"`
	Email       string    `gorm:"column:email"`
	Nickname    *string   `gorm:"column:nickname"`
	CreatedAt   time.Time `gorm:"column:created_at"`
}

func (userModel) TableName() string { return "users" }

func openTestGormDB(t *testing.T) *gorm.DB {
	t.Helper()
	sqlDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	_, err = sqlDB.Exec(`CREATE TABLE users (
		id TEXT PRIMARY KEY,
		display_name TEXT NOT NULL,
		email TEXT NOT NULL,
		nickname TEXT NULL,
		created_at DATETIME NOT NULL
	)`)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}

	db, err := gorm.Open(minimalSQLiteDialector{conn: sqlDB}, &gorm.Config{})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	return db
}

func TestGormCRUDListPaginationNullsLastAndClearMap(t *testing.T) {
	t.Parallel()

	db := openTestGormDB(t)
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	seed := []userModel{
		{ID: "u-1", DisplayName: "Alice", Email: "alice@example.com", Nickname: new("ali"), CreatedAt: t0.Add(2 * time.Minute)},
		{ID: "u-2", DisplayName: "Bob", Email: "bob@example.com", Nickname: new("bobby"), CreatedAt: t0.Add(1 * time.Minute)},
		{ID: "u-3", DisplayName: "Charlie", Email: "charlie@example.com", Nickname: nil, CreatedAt: t0.Add(2 * time.Minute)},
		{ID: "u-4", DisplayName: "Alicia", Email: "alicia@corp.dev", Nickname: new("lia"), CreatedAt: t0},
	}
	for _, row := range seed {
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("seed user %s: %v", row.ID, err)
		}
	}

	plan := corecrud.MustBuildResourcePlan[*examplev1.User](examplev1.UserCRUDDescriptor())
	fields, err := gormcrud.NewListFields[userModel](
		gormcrud.Bind(examplev1.UserFields.DisplayName, "display_name").Filter().Order(),
		gormcrud.Bind(examplev1.UserFields.Email, "email").Filter(),
		gormcrud.Bind(examplev1.UserFields.Nickname, "nickname").Filter().Order().Nullable(),
		gormcrud.Bind(examplev1.UserFields.CreateTime, "created_at").Filter().Order(),
		gormcrud.DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderDescending),
		gormcrud.CursorKey[string]("id", corecrud.OrderAscending),
	)
	if err != nil {
		t.Fatalf("NewListFields: %v", err)
	}

	// Page 1: NULLS LAST descending on nickname -> u-4 (lia), u-2 (bobby)
	q1, err := plan.PrepareList(corecrud.ListInput{
		Collection:   "tenants/t1/users",
		OrderBy:      "nickname desc",
		PageSize:     2,
		IncludeTotal: true,
	})
	if err != nil {
		t.Fatalf("PrepareList p1: %v", err)
	}
	res1, err := gormcrud.List(t.Context(), db.Model(&userModel{}), q1, fields, []byte("scope:t1"))
	if err != nil {
		t.Fatalf("List p1: %v", err)
	}
	if total, ok := res1.TotalSize(); !ok || total != 4 {
		t.Fatalf("total = (%d, %v), want (4, true)", total, ok)
	}
	if got := res1.Items(); len(got) != 2 || got[0].ID != "u-4" || got[1].ID != "u-2" || res1.NextPageToken() == "" {
		t.Fatalf("page1 = (%+v, token=%q)", got, res1.NextPageToken())
	}

	// Page 2: u-1 (ali), u-3 (NULL last)
	q2, err := plan.PrepareList(corecrud.ListInput{
		Collection: "tenants/t1/users",
		OrderBy:    "nickname desc",
		PageSize:   2,
		PageToken:  res1.NextPageToken(),
	})
	if err != nil {
		t.Fatalf("PrepareList p2: %v", err)
	}
	res2, err := gormcrud.List(t.Context(), db.Model(&userModel{}), q2, fields, []byte("scope:t1"))
	if err != nil {
		t.Fatalf("List p2: %v", err)
	}
	if got := res2.Items(); len(got) != 2 || got[0].ID != "u-1" || got[1].ID != "u-3" || res2.NextPageToken() != "" {
		t.Fatalf("page2 = (%+v, token=%q)", got, res2.NextPageToken())
	}

	// Cross-scope token fails with INVALID_PAGE_TOKEN
	if _, err := gormcrud.List(t.Context(), db.Model(&userModel{}), q2, fields, []byte("scope:t2")); !crudpb.IsCrudErrorReasonInvalidPageToken(err) {
		t.Fatalf("cross-scope error = %v, want INVALID_PAGE_TOKEN", err)
	}

	// ClearHelper resolves absent WriteMask fields into explicit map[string]any entries
	ch, err := gormcrud.NewClearHelper(
		gormcrud.ClearValue(examplev1.UserUpdateFields.DisplayName, ""),
	)
	if err != nil {
		t.Fatalf("NewClearHelper: %v", err)
	}
	prepared, err := plan.PrepareUpdate(
		&examplev1.User{Name: "tenants/t1/users/u-1"},
		&fieldmaskpb.FieldMask{Paths: []string{"nickname", "display_name"}},
	)
	if err != nil {
		t.Fatalf("PrepareUpdate: %v", err)
	}
	clearMap, err := ch.ClearMap(prepared.Resource(), prepared.WriteMask())
	if err != nil {
		t.Fatalf("ClearMap: %v", err)
	}
	if v, ok := clearMap["nickname"]; !ok || v != nil {
		t.Fatalf("clearMap[nickname] = (%v, %v), want (nil, true)", v, ok)
	}
	if v, ok := clearMap["display_name"]; !ok || v != "" {
		t.Fatalf("clearMap[display_name] = (%v, %v), want (\"\", true)", v, ok)
	}
	if err := db.Model(&userModel{}).Where("id = ?", "u-1").Updates(clearMap).Error; err != nil {
		t.Fatalf("db.Updates(clearMap): %v", err)
	}
	var reloaded userModel
	if err := db.First(&reloaded, "id = ?", "u-1").Error; err != nil {
		t.Fatalf("reload u-1: %v", err)
	}
	if reloaded.Nickname != nil || reloaded.DisplayName != "" {
		t.Fatalf("reloaded u-1 = %+v, want cleared nickname and empty display_name", reloaded)
	}
}
