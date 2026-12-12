package crud

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
	annotations "google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

type dynamicFilterResource struct {
	fields map[string]FieldPlan
}

func (resource dynamicFilterResource) Field(path string) (FieldPlan, bool) {
	field, ok := resource.fields[path]
	return field, ok
}

func TestPrepareListParsesFilterAndOrderBy(t *testing.T) {
	t.Parallel()

	plan := MustBuildResourcePlan[*examplev1.User](examplev1.UserCRUDDescriptor())
	query, err := plan.PrepareList(ListInput{
		Filter:  `(display_name = "Alice" OR email != "blocked@example.com") AND create_time >= timestamp("2026-01-01T00:00:00Z")`,
		OrderBy: " display_name   asc, create_time desc ",
	})
	if err != nil {
		t.Fatalf("PrepareList: %v", err)
	}
	if got, want := query.Filter().String(), `(display_name = "Alice" OR email != "blocked@example.com") AND create_time >= timestamp("2026-01-01T00:00:00Z")`; got != want {
		t.Fatalf("Filter.String() = %q, want %q", got, want)
	}
	if got, want := query.OrderBy().String(), "display_name, create_time desc"; got != want {
		t.Fatalf("OrderBy.String() = %q, want %q", got, want)
	}
	terms := query.OrderBy().Terms()
	if len(terms) != 2 || terms[0].Direction() != OrderAscending || terms[1].Direction() != OrderDescending {
		t.Fatalf("OrderBy.Terms() = %v", terms)
	}

	nullQuery, err := plan.PrepareList(ListInput{Filter: `nickname = null`})
	if err != nil {
		t.Fatalf("PrepareList(null): %v", err)
	}
	if got := nullQuery.Filter().Root().Value().Kind(); got != FilterValueNull {
		t.Fatalf("filter value kind = %v, want FilterValueNull", got)
	}
}

func TestPrepareListRejectsInvalidFilterAndOrderBy(t *testing.T) {
	t.Parallel()

	plan := MustBuildResourcePlan[*examplev1.User](examplev1.UserCRUDDescriptor())
	for _, filter := range []string{
		`display_name`,
		`NOT display_name = "Alice"`,
		`display_name:"Ali"`,
		`name = "tenants/acme/users/u-1"`,
		`temporary_password = "secret"`,
		`display_name = 1`,
		`create_time = "not-a-time"`,
		`startsWith(display_name, "A")`,
		`(((((((((display_name = "Alice")))))))))`,
		`display_name = "` + strings.Repeat("x", filterMaxBytes) + `"`,
	} {
		if _, err := plan.PrepareList(ListInput{Filter: filter}); !crudpb.IsCrudErrorReasonInvalidFilter(err) {
			t.Fatalf("PrepareList(filter=%q) error = %v, want INVALID_FILTER", filter, err)
		}
	}

	for _, orderBy := range []string{
		"-create_time",
		"create_time ascending",
		"create_time desc nulls last",
		"create_time, create_time desc",
		"missing",
		"name",
		"temporary_password",
		"display_name,,email",
	} {
		if _, err := plan.PrepareList(ListInput{OrderBy: orderBy}); !crudpb.IsCrudErrorReasonInvalidOrderBy(err) {
			t.Fatalf("PrepareList(orderBy=%q) error = %v, want INVALID_ORDER_BY", orderBy, err)
		}
	}
}

func TestParseFilterSupportsScalarsContainmentAndLargeIntegers(t *testing.T) {
	t.Parallel()

	resource := newDynamicFilterResource(t)
	for _, filter := range []string{
		`enabled = true`,
		`flags:true`,
		`tags:"blue"`,
		`roles:ACTIVE`,
		`display_name = null AND enabled = true`,
		`display_name = "foo*"`,
		`display_name != "*foo"`,
		`display_name < "foo\\*"`,
		`tags:"foo\\*"`,
		`display_name = "\u0000"`,
	} {
		if _, err := parseFilter(filter, resource); err != nil {
			t.Fatalf("parseFilter(%q): %v", filter, err)
		}
	}

	for _, rejected := range []struct {
		filter string
		want   string
	}{
		{`display_name < "foo*"`, "only supports = and !="},
		{`tags:"foo*"`, "requires an exact string"},
		{`count = "*"`, "expected integer literal"},
		{`count = __servora_int64("7")`, "not supported"},
		{`unsigned = __servora_uint64("7")`, "not supported"},
		{`unsigned = 18446744073709551616`, "out of range"},
		{`count = -9223372036854775809`, "out of range"},
		{`credentials.secret = "x"`, "not queryable"},
	} {
		_, err := parseFilter(rejected.filter, resource)
		if err == nil || !strings.Contains(err.Error(), rejected.want) {
			t.Fatalf("parseFilter(%q) error = %v, want substring %q", rejected.filter, err, rejected.want)
		}
	}

	small, err := parseFilter(`unsigned = 7`, resource)
	if err != nil {
		t.Fatalf("parseFilter small: %v", err)
	}
	large, err := parseFilter(`unsigned = 18446744073709551615`, resource)
	if err != nil {
		t.Fatalf("parseFilter large: %v", err)
	}
	if got, ok := large.Root().Value().Uint64Value(); !ok || got != math.MaxUint64 {
		t.Fatalf("uint64 value = (%d, %v), want (%d, true)", got, ok, uint64(math.MaxUint64))
	}
	if small.NodeCount() != large.NodeCount() {
		t.Fatalf("node counts differ: small=%d large=%d", small.NodeCount(), large.NodeCount())
	}

	minInt, err := parseFilter(`count = -9223372036854775808`, resource)
	if err != nil {
		t.Fatalf("parseFilter min int64: %v", err)
	}
	if got, ok := minInt.Root().Value().Int64Value(); !ok || got != math.MinInt64 {
		t.Fatalf("int64 value = (%d, %v), want (%d, true)", got, ok, int64(math.MinInt64))
	}

	enumFilter, err := parseFilter(`roles:ACTIVE`, resource)
	if err != nil {
		t.Fatalf("parse enum filter: %v", err)
	}
	if got, ok := enumFilter.Root().Value().EnumSymbol(); !ok || got != "ACTIVE" {
		t.Fatalf("EnumSymbol() = (%q, %v), want (ACTIVE, true)", got, ok)
	}
	if _, ok := enumFilter.Root().Value().StringMatch(); ok {
		t.Fatal("enum literal reported a string match")
	}
}

func TestParseProtoDurationUsesStrictDecimalSyntax(t *testing.T) {
	t.Parallel()

	valid, err := parseProtoDuration("-1.000000001s")
	if err != nil {
		t.Fatalf("parseProtoDuration valid: %v", err)
	}
	if valid.Seconds != -1 || valid.Nanos != -1 {
		t.Fatalf("duration = (%d, %d), want (-1, -1)", valid.Seconds, valid.Nanos)
	}
	for _, value := range []string{"1e3s", "1.0000000001s", "+1s", ".5s", "1.s"} {
		if _, err := parseProtoDuration(value); err == nil {
			t.Fatalf("parseProtoDuration accepted %q", value)
		}
	}
}

type stringMatchConformance struct {
	Valid []struct {
		Name            string `json:"name"`
		WireFilter      string `json:"wireFilter"`
		Kind            string `json:"kind"`
		Literal         string `json:"literal"`
		CanonicalFilter string `json:"canonicalFilter"`
	} `json:"valid"`
	Invalid []struct {
		Name          string `json:"name"`
		WireFilter    string `json:"wireFilter"`
		ErrorContains string `json:"errorContains"`
	} `json:"invalid"`
}

func TestStringMatchConformanceVectors(t *testing.T) {
	t.Parallel()

	contents, err := os.ReadFile("testdata/string_matches.json")
	if err != nil {
		t.Fatalf("read string match vectors: %v", err)
	}
	var vectors stringMatchConformance
	if err := json.Unmarshal(contents, &vectors); err != nil {
		t.Fatalf("decode string match vectors: %v", err)
	}
	plan := MustBuildResourcePlan[*examplev1.User](examplev1.UserCRUDDescriptor())

	for _, vector := range vectors.Valid {
		t.Run(vector.Name, func(t *testing.T) {
			query, err := plan.PrepareList(ListInput{Filter: vector.WireFilter})
			if err != nil {
				t.Fatalf("PrepareList(%q): %v", vector.WireFilter, err)
			}
			match, ok := query.Filter().Root().Value().StringMatch()
			if !ok {
				t.Fatal("StringMatch() = (_, false), want typed string match")
			}
			if got, want := match.Kind(), conformanceStringMatchKind(t, vector.Kind); got != want {
				t.Fatalf("StringMatch.Kind() = %v, want %v", got, want)
			}
			if got, want := match.Literal(), vector.Literal; got != want {
				t.Fatalf("StringMatch.Literal() = %q, want %q", got, want)
			}
			if got, want := query.Filter().String(), vector.CanonicalFilter; got != want {
				t.Fatalf("Filter.String() = %q, want %q", got, want)
			}
			roundTrip, err := plan.PrepareList(ListInput{Filter: query.Filter().String()})
			if err != nil {
				t.Fatalf("PrepareList(canonical): %v", err)
			}
			if got, want := roundTrip.Filter().String(), vector.CanonicalFilter; got != want {
				t.Fatalf("round-trip Filter.String() = %q, want %q", got, want)
			}
		})
	}

	for _, vector := range vectors.Invalid {
		t.Run(vector.Name, func(t *testing.T) {
			_, err := plan.PrepareList(ListInput{Filter: vector.WireFilter})
			if err == nil || !strings.Contains(err.Error(), vector.ErrorContains) {
				t.Fatalf("PrepareList(%q) error = %v, want substring %q", vector.WireFilter, err, vector.ErrorContains)
			}
		})
	}
}

func conformanceStringMatchKind(t *testing.T, value string) StringMatchKind {
	t.Helper()
	switch value {
	case "Exact":
		return StringMatchExact
	case "Prefix":
		return StringMatchPrefix
	case "Suffix":
		return StringMatchSuffix
	case "Contains":
		return StringMatchContains
	default:
		t.Fatalf("unsupported conformance string match kind %q", value)
		return StringMatchInvalid
	}
}

func newDynamicFilterResource(t *testing.T) dynamicFilterResource {
	t.Helper()
	inputOnlyOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(inputOnlyOpts, annotations.E_FieldBehavior, []annotations.FieldBehavior{annotations.FieldBehavior_INPUT_ONLY})

	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    new("filter_test.proto"),
		Package: new("crudtest"),
		Syntax:  new("proto3"),
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name: new("Status"),
			Value: []*descriptorpb.EnumValueDescriptorProto{
				{Name: new("STATUS_UNSPECIFIED"), Number: new(int32(0))},
				{Name: new("ACTIVE"), Number: new(int32(1))},
			},
		}},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: new("Credentials"),
				Field: []*descriptorpb.FieldDescriptorProto{
					fieldDescriptor("secret", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING, descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL, "", nil),
				},
			},
			{
				Name: new("Resource"),
				Field: []*descriptorpb.FieldDescriptorProto{
					fieldDescriptor("enabled", 1, descriptorpb.FieldDescriptorProto_TYPE_BOOL, descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL, "", nil),
					fieldDescriptor("flags", 2, descriptorpb.FieldDescriptorProto_TYPE_BOOL, descriptorpb.FieldDescriptorProto_LABEL_REPEATED, "", nil),
					fieldDescriptor("tags", 3, descriptorpb.FieldDescriptorProto_TYPE_STRING, descriptorpb.FieldDescriptorProto_LABEL_REPEATED, "", nil),
					fieldDescriptor("roles", 4, descriptorpb.FieldDescriptorProto_TYPE_ENUM, descriptorpb.FieldDescriptorProto_LABEL_REPEATED, ".crudtest.Status", nil),
					fieldDescriptor("count", 5, descriptorpb.FieldDescriptorProto_TYPE_INT64, descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL, "", nil),
					fieldDescriptor("unsigned", 6, descriptorpb.FieldDescriptorProto_TYPE_UINT64, descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL, "", nil),
					fieldDescriptor("display_name", 7, descriptorpb.FieldDescriptorProto_TYPE_STRING, descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL, "", nil),
					fieldDescriptor("credentials", 8, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL, ".crudtest.Credentials", inputOnlyOpts),
				},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("protodesc.NewFile: %v", err)
	}
	descriptor := file.Messages().ByName("Resource")
	fields := make(map[string]FieldPlan)
	var identifiers []protoreflect.FieldDescriptor
	scanFields(fields, descriptor, "", map[protoreflect.FullName]bool{}, &identifiers)
	plan := &ResourcePlan[proto.Message]{descriptor: descriptor, fields: fields}
	for path, field := range fields {
		if plan.isQueryablePath(path, field) {
			field.queryable = true
			fields[path] = field
		}
	}
	return dynamicFilterResource{fields: fields}
}

func fieldDescriptor(
	name string,
	number int32,
	fieldType descriptorpb.FieldDescriptorProto_Type,
	label descriptorpb.FieldDescriptorProto_Label,
	typeName string,
	options *descriptorpb.FieldOptions,
) *descriptorpb.FieldDescriptorProto {
	field := &descriptorpb.FieldDescriptorProto{
		Name:    new(name),
		Number:  new(number),
		Type:    &fieldType,
		Label:   &label,
		Options: options,
	}
	if typeName != "" {
		field.TypeName = new(typeName)
	}
	return field
}
