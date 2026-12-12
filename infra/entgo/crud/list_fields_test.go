package crud

import (
	"strings"
	"testing"

	corecrud "github.com/Servora-Kit/servora/crud"
	nestedpb "github.com/Servora-Kit/servora/crud/mapper/testdata/nestedpb"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
)

func TestNewListFieldsBuildsImmutableOrderContract(t *testing.T) {
	t.Parallel()

	fields, err := NewListFields[struct{}](
		Columns(testValidColumn("created_at", "nickname", "id")),
		Bind(examplev1.UserFields.CreateTime, "created_at").Filter().Order(),
		Bind(examplev1.UserFields.Nickname, "nickname").Filter().Order().Nullable(),
		DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderDescending),
		CursorKey[uint32]("id", corecrud.OrderAscending),
	)
	if err != nil {
		t.Fatalf("NewListFields: %v", err)
	}

	terms, err := fields.resolveOrder(corecrud.OrderExpression{})
	if err != nil {
		t.Fatalf("resolveOrder default order: %v", err)
	}
	if got, want := len(terms), 2; got != want {
		t.Fatalf("final order term count = %d, want %d", got, want)
	}
	if terms[0].key != "created_at" || terms[0].logicalType != corecrud.LogicalTimestamp || terms[0].profileID != "proto/timestamp:v1" || terms[0].direction != corecrud.OrderDescending {
		t.Fatalf("first term = %+v", terms[0])
	}
	if terms[1].key != "id" {
		t.Fatalf("cursor term = %+v", terms[1])
	}
}

func TestNewListFieldsRejectsInvalidStaticConfiguration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		options []ListFieldsOption
		want    string
	}{
		{
			name: "missing columns",
			options: []ListFieldsOption{
				Bind(examplev1.UserFields.CreateTime, "created_at").Order(),
				DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderAscending),
				CursorKey[uint32]("id", corecrud.OrderAscending),
			},
			want: "Columns is required",
		},
		{
			name: "unknown bound column",
			options: []ListFieldsOption{
				Columns(testValidColumn("id")),
				Bind(examplev1.UserFields.CreateTime, "created_at").Order(),
				DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderAscending),
				CursorKey[uint32]("id", corecrud.OrderAscending),
			},
			want: "not generated for this table",
		},
		{
			name: "missing default order",
			options: []ListFieldsOption{
				Columns(testValidColumn("created_at", "id")),
				Bind(examplev1.UserFields.CreateTime, "created_at").Order(),
				CursorKey[uint32]("id", corecrud.OrderAscending),
			},
			want: "default order is empty",
		},
		{
			name: "missing cursor key",
			options: []ListFieldsOption{
				Columns(testValidColumn("created_at")),
				Bind(examplev1.UserFields.CreateTime, "created_at").Order(),
				DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderAscending),
			},
			want: "cursor key is empty",
		},
		{
			name: "default lacks order capability",
			options: []ListFieldsOption{
				Columns(testValidColumn("created_at", "id")),
				Bind(examplev1.UserFields.CreateTime, "created_at").Filter(),
				DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderAscending),
				CursorKey[uint32]("id", corecrud.OrderAscending),
			},
			want: "has no Order capability",
		},
		{
			name: "duplicate field binding",
			options: []ListFieldsOption{
				Columns(testValidColumn("created_at", "id")),
				Bind(examplev1.UserFields.CreateTime, "created_at").Order(),
				Bind(examplev1.UserFields.CreateTime, "created_at").Filter(),
				DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderAscending),
				CursorKey[uint32]("id", corecrud.OrderAscending),
			},
			want: "bound more than once",
		},
		{
			name: "unsupported cursor type",
			options: []ListFieldsOption{
				Columns(testValidColumn("created_at", "id")),
				Bind(examplev1.UserFields.CreateTime, "created_at").Order(),
				DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderAscending),
				CursorKey[complex64]("id", corecrud.OrderAscending),
			},
			want: "cursor key Go type complex64 is unsupported",
		},
		{
			name: "WithEnum on non-enum field",
			options: []ListFieldsOption{
				Columns(testValidColumn("email", "created_at", "id")),
				WithEnum(
					Bind(examplev1.UserFields.Email, "email").Filter(),
					func(nestedpb.AccountStatus) (string, error) { return "active", nil },
					func(string) (nestedpb.AccountStatus, error) { return nestedpb.AccountStatus_ACCOUNT_STATUS_ACTIVE, nil },
				),
				Bind(examplev1.UserFields.CreateTime, "created_at").Order(),
				DefaultOrder(examplev1.UserFields.CreateTime, corecrud.OrderAscending),
				CursorKey[uint32]("id", corecrud.OrderAscending),
			},
			want: "WithEnum requires a protobuf enum field",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewListFields[struct{}](test.options...)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("NewListFields error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestBindingFluentMethodsReturnCopies(t *testing.T) {
	t.Parallel()

	base := Bind(examplev1.UserFields.CreateTime, "created_at")
	filter := base.Filter()
	ordered := filter.Order()
	if base.filter || base.order {
		t.Fatal("base binding was mutated")
	}
	if !filter.filter || filter.order {
		t.Fatal("Filter did not return an isolated configured copy")
	}
	if !ordered.filter || !ordered.order {
		t.Fatal("Order did not preserve Filter on its returned copy")
	}
}

func testValidColumn(columns ...string) ValidColumn {
	allowed := make(map[string]struct{}, len(columns))
	for _, column := range columns {
		allowed[column] = struct{}{}
	}
	return func(column string) bool {
		_, ok := allowed[column]
		return ok
	}
}
