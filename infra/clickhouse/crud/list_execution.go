package crud

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	corecrud "github.com/Servora-Kit/servora/crud"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Executor is the minimal ClickHouse query surface satisfied by clickhouse-go/v2 driver.Conn.
type Executor interface {
	Select(ctx context.Context, dest any, query string, args ...any) error
	QueryRow(ctx context.Context, query string, args ...any) driver.Row
}

// Predicate carries one parameterized ClickHouse WHERE fragment with positional ? arguments.
type Predicate struct {
	SQL  string
	Args []any
}

// Where builds a Predicate fragment.
func Where(sql string, args ...any) Predicate {
	return Predicate{SQL: strings.TrimSpace(sql), Args: slices.Clone(args)}
}

// TableSpec defines the SELECT columns, FROM clause (e.g. "audit_events FINAL"),
// optional business scope BaseWhere predicates, and optional ClickHouse SETTINGS clause.
type TableSpec struct {
	Select    string
	From      string
	BaseWhere []Predicate
	Settings  string
}

// BuiltListQuery exposes the compiled ClickHouse count and page SQL statements and bound arguments.
type BuiltListQuery struct {
	CountSQL    string
	CountArgs   []any
	PageSQL     string
	PageArgs    []any
	fingerprint [32]byte
	order       []orderTerm
}

// List resolves query against fields, runs optional Count and keyset-paginated Select on exec,
// and returns a backend-neutral corecrud.ListResult[Row].
func List[Row any](
	ctx context.Context,
	exec Executor,
	table TableSpec,
	query corecrud.ListQuery,
	fields *ListFields[Row],
	scopeFingerprint []byte,
) (corecrud.ListResult[Row], error) {
	if exec == nil {
		return corecrud.ListResult[Row]{}, corecrud.InternalError("executor", "clickhouse executor is nil")
	}
	built, err := BuildListSQL(table, query, fields, scopeFingerprint)
	if err != nil {
		return corecrud.ListResult[Row]{}, err
	}

	var totalSize *int64
	if query.IncludeTotal() {
		var count int64
		if err := exec.QueryRow(ctx, built.CountSQL, built.CountArgs...).Scan(&count); err != nil {
			return corecrud.ListResult[Row]{}, err
		}
		totalSize = &count
	}

	var rows []Row
	if err := exec.Select(ctx, &rows, built.PageSQL, built.PageArgs...); err != nil {
		return corecrud.ListResult[Row]{}, err
	}

	pageSize := int(query.PageSize())
	hasNext := len(rows) > pageSize
	if hasNext {
		rows = rows[:pageSize]
	}

	var nextPageToken string
	if hasNext {
		cursorVals, err := fields.extractCursor(rows[len(rows)-1], built.order)
		if err != nil {
			return corecrud.ListResult[Row]{}, err
		}
		nextPageToken, err = query.EncodePageToken(built.fingerprint, cursorVals)
		if err != nil {
			return corecrud.ListResult[Row]{}, err
		}
	}

	return corecrud.NewListResult(query, rows, nextPageToken, totalSize)
}

// BuildListSQL compiles count and page ClickHouse SQL queries without executing them.
func BuildListSQL[Row any](
	table TableSpec,
	query corecrud.ListQuery,
	fields *ListFields[Row],
	scopeFingerprint []byte,
) (BuiltListQuery, error) {
	if fields == nil {
		return BuiltListQuery{}, corecrud.InternalError("list_fields", "clickhouse list fields is nil")
	}
	if strings.TrimSpace(table.Select) == "" || strings.TrimSpace(table.From) == "" {
		return BuiltListQuery{}, corecrud.InternalError("table", "Select and From clauses are required")
	}
	if query.Skip() > int64(math.MaxInt) {
		return BuiltListQuery{}, corecrud.InvalidFieldValue("skip", "exceeds platform int range")
	}

	var filterSQL string
	var filterArgs []any
	if !query.Filter().Empty() {
		var err error
		filterSQL, filterArgs, err = fields.compileFilterNode(query.Filter().Root())
		if err != nil {
			return BuiltListQuery{}, err
		}
	}

	order, err := fields.resolveOrder(query.OrderBy())
	if err != nil {
		return BuiltListQuery{}, err
	}

	fpTerms := make([]corecrud.FingerprintOrderTerm, len(order))
	specs := make([]corecrud.CursorSpec, len(order))
	for i, term := range order {
		fpTerms[i] = corecrud.FingerprintOrderTerm{
			Key:         term.key,
			FieldPath:   term.fieldPath,
			ProfileID:   term.profileID,
			LogicalType: term.logicalType,
			Direction:   term.direction,
			Nullable:    term.nullable,
		}
		specs[i] = corecrud.CursorSpec{
			Key:         term.key,
			LogicalType: term.logicalType,
			Nullable:    term.nullable,
		}
	}
	fingerprint := corecrud.ComputeContextFingerprint(corecrud.ContextFingerprintInput{
		ResourceType:     query.ResourceType(),
		Collection:       query.Collection(),
		Filter:           query.Filter().String(),
		Order:            fpTerms,
		ScopeFingerprint: slices.Clone(scopeFingerprint),
	})

	var cursorSQL string
	var cursorArgs []any
	if payload := query.PageTokenPayload(); payload != nil {
		validated, valErr := corecrud.ValidatePageTokenPayload(payload, fingerprint, specs)
		if valErr != nil {
			return BuiltListQuery{}, valErr
		}
		sqlArgs := make([]any, len(validated))
		for i, term := range order {
			col := fields.orderByKey[term.key]
			arg, convErr := col.cursorSQLArg(validated[i])
			if convErr != nil {
				return BuiltListQuery{}, corecrud.InvalidPageToken("page_token", "cursor[%d]: %v", i, convErr)
			}
			sqlArgs[i] = arg
		}
		cursorSQL, cursorArgs = fields.buildKeysetSQL(order, validated, sqlArgs)
	}

	baseConds := make([]string, 0, len(table.BaseWhere)+2)
	baseArgs := make([]any, 0, len(filterArgs)+4)
	for _, bw := range table.BaseWhere {
		if bw.SQL == "" {
			continue
		}
		baseConds = append(baseConds, "("+bw.SQL+")")
		baseArgs = append(baseArgs, bw.Args...)
	}
	if filterSQL != "" {
		baseConds = append(baseConds, "("+filterSQL+")")
		baseArgs = append(baseArgs, filterArgs...)
	}

	var countWhere string
	if len(baseConds) > 0 {
		countWhere = " WHERE " + strings.Join(baseConds, " AND ")
	}
	countSQL := fmt.Sprintf("SELECT toInt64(count()) FROM %s%s", strings.TrimSpace(table.From), countWhere)
	if s := strings.TrimSpace(table.Settings); s != "" {
		countSQL += " SETTINGS " + s
	}

	pageConds := slices.Clone(baseConds)
	pageArgs := slices.Clone(baseArgs)
	if cursorSQL != "" {
		pageConds = append(pageConds, "("+cursorSQL+")")
		pageArgs = append(pageArgs, cursorArgs...)
	}

	var pageWhere string
	if len(pageConds) > 0 {
		pageWhere = " WHERE " + strings.Join(pageConds, " AND ")
	}
	orderParts := make([]string, len(order))
	for i, term := range order {
		col := fields.orderByKey[term.key]
		dir := "ASC"
		if term.direction == corecrud.OrderDescending {
			dir = "DESC"
		}
		if col.nullable {
			orderParts[i] = fmt.Sprintf("%s %s NULLS LAST", col.column, dir)
		} else {
			orderParts[i] = fmt.Sprintf("%s %s", col.column, dir)
		}
	}

	var pageSQL strings.Builder
	fmt.Fprintf(&pageSQL, "SELECT %s FROM %s%s ORDER BY %s LIMIT ?",
		strings.TrimSpace(table.Select),
		strings.TrimSpace(table.From),
		pageWhere,
		strings.Join(orderParts, ", "),
	)
	pageArgs = append(pageArgs, int(query.PageSize())+1)
	if query.Skip() > 0 {
		pageSQL.WriteString(" OFFSET ?")
		pageArgs = append(pageArgs, int(query.Skip()))
	}
	if s := strings.TrimSpace(table.Settings); s != "" {
		pageSQL.WriteString(" SETTINGS ")
		pageSQL.WriteString(s)
	}

	return BuiltListQuery{
		CountSQL:    countSQL,
		CountArgs:   baseArgs,
		PageSQL:     pageSQL.String(),
		PageArgs:    pageArgs,
		fingerprint: fingerprint,
		order:       order,
	}, nil
}

func (fields *ListFields[Row]) resolveOrder(orderExpr corecrud.OrderExpression) ([]orderTerm, error) {
	var resolved []orderTerm
	seen := make(map[string]struct{})
	if !orderExpr.Empty() {
		for _, term := range orderExpr.Terms() {
			path := term.Field().Path()
			col, ok := fields.orderByPath[path]
			if !ok {
				return nil, corecrud.InvalidOrderBy("order_by", "field %q is not orderable", path)
			}
			if _, dup := seen[col.key]; dup {
				continue
			}
			seen[col.key] = struct{}{}
			resolved = append(resolved, orderTerm{
				key:         col.key,
				fieldPath:   col.path,
				profileID:   col.profileID,
				logicalType: col.logicalType,
				direction:   term.Direction(),
				nullable:    col.nullable,
			})
		}
	} else {
		for _, def := range fields.defaults {
			if _, dup := seen[def.key]; dup {
				continue
			}
			seen[def.key] = struct{}{}
			resolved = append(resolved, def)
		}
	}
	for _, ck := range fields.cursorKeys {
		if _, dup := seen[ck.key]; dup {
			continue
		}
		seen[ck.key] = struct{}{}
		resolved = append(resolved, ck)
	}
	return resolved, nil
}

func (fields *ListFields[Row]) compileFilterNode(node corecrud.FilterNode) (string, []any, error) {
	switch node.Kind() {
	case corecrud.FilterNodeAnd, corecrud.FilterNodeOr:
		joiner := " AND "
		if node.Kind() == corecrud.FilterNodeOr {
			joiner = " OR "
		}
		parts := make([]string, 0, len(node.Children()))
		var args []any
		for _, child := range node.Children() {
			s, a, err := fields.compileFilterNode(child)
			if err != nil {
				return "", nil, err
			}
			parts = append(parts, "("+s+")")
			args = append(args, a...)
		}
		return strings.Join(parts, joiner), args, nil

	case corecrud.FilterNodeComparison:
		field, _ := node.Field()
		col, ok := fields.filterByPath[field.Path()]
		if !ok {
			return "", nil, corecrud.InvalidFilter("filter", "field %q is not filterable", field.Path())
		}
		val := node.Value()
		op := node.Operator()
		if val.Kind() == corecrud.FilterValueNull {
			if !col.nullable {
				return "", nil, corecrud.InvalidFilter("filter", "field %q is not nullable", field.Path())
			}
			if op == corecrud.FilterOperatorEqual {
				return col.column + " IS NULL", nil, nil
			}
			if op == corecrud.FilterOperatorNotEqual {
				return col.column + " IS NOT NULL", nil, nil
			}
			return "", nil, corecrud.InvalidFilter("filter", "null only supports = and !=")
		}
		if col.queryConv != nil {
			arg, err := col.queryConv(val)
			if err != nil {
				return "", nil, corecrud.InvalidFilter("filter", "field %q: %v", field.Path(), err)
			}
			return fmt.Sprintf("%s %s ?", col.column, sqlOperator(op)), []any{arg}, nil
		}
		if val.Kind() == corecrud.FilterValueString {
			match, _ := val.StringMatch()
			switch match.Kind() {
			case corecrud.StringMatchPrefix:
				return likeExpr(col.column, op), []any{escapeLike(match.Literal()) + "%"}, nil
			case corecrud.StringMatchSuffix:
				return likeExpr(col.column, op), []any{"%" + escapeLike(match.Literal())}, nil
			case corecrud.StringMatchContains:
				return likeExpr(col.column, op), []any{"%" + escapeLike(match.Literal()) + "%"}, nil
			default:
				return fmt.Sprintf("%s %s ?", col.column, sqlOperator(op)), []any{match.Literal()}, nil
			}
		}
		arg, err := filterLiteralToArg(val)
		if err != nil {
			return "", nil, corecrud.InvalidFilter("filter", "field %q: %v", field.Path(), err)
		}
		return fmt.Sprintf("%s %s ?", col.column, sqlOperator(op)), []any{arg}, nil

	default:
		return "", nil, corecrud.InvalidFilter("filter", "unsupported filter operator")
	}
}

func likeExpr(col string, op corecrud.FilterOperator) string {
	if op == corecrud.FilterOperatorNotEqual {
		return col + " NOT LIKE ?"
	}
	return col + " LIKE ?"
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func sqlOperator(op corecrud.FilterOperator) string {
	switch op {
	case corecrud.FilterOperatorEqual:
		return "="
	case corecrud.FilterOperatorNotEqual:
		return "!="
	case corecrud.FilterOperatorLess:
		return "<"
	case corecrud.FilterOperatorLessEqual:
		return "<="
	case corecrud.FilterOperatorGreater:
		return ">"
	case corecrud.FilterOperatorGreaterEqual:
		return ">="
	default:
		return "="
	}
}

func filterLiteralToArg(val corecrud.FilterValue) (any, error) {
	switch val.Kind() {
	case corecrud.FilterValueBool:
		v, _ := val.BoolValue()
		return v, nil
	case corecrud.FilterValueEnum:
		v, _ := val.EnumNumber()
		return int32(v), nil
	case corecrud.FilterValueInt64:
		v, _ := val.Int64Value()
		return v, nil
	case corecrud.FilterValueUint64:
		v, _ := val.Uint64Value()
		return v, nil
	case corecrud.FilterValueDouble:
		v, _ := val.DoubleValue()
		return v, nil
	case corecrud.FilterValueTimestamp:
		v, _ := val.TimestampValue()
		return v.UTC(), nil
	default:
		return nil, fmt.Errorf("unsupported filter literal kind %d", val.Kind())
	}
}

func (col compiledColumn) cursorSQLArg(cv corecrud.CursorValue) (any, error) {
	if cv.IsNull() {
		return nil, nil
	}
	if col.cursorToSQL != nil {
		return col.cursorToSQL(cv)
	}
	switch cv.LogicalType() {
	case corecrud.LogicalString:
		v, _ := cv.StringValue()
		return v, nil
	case corecrud.LogicalBool:
		v, _ := cv.BoolValue()
		return v, nil
	case corecrud.LogicalEnum, corecrud.LogicalInt32, corecrud.LogicalInt64:
		v, _ := cv.Int64Value()
		return v, nil
	case corecrud.LogicalUint32, corecrud.LogicalUint64:
		v, _ := cv.Uint64Value()
		return v, nil
	case corecrud.LogicalFloat32, corecrud.LogicalFloat64:
		v, _ := cv.DoubleValue()
		return v, nil
	case corecrud.LogicalBytes:
		v, _ := cv.BytesValue()
		return v, nil
	case corecrud.LogicalTimestamp:
		v, _ := cv.TimestampValue()
		return v.UTC(), nil
	default:
		return nil, fmt.Errorf("unsupported cursor logical type %q", cv.LogicalType())
	}
}

func (fields *ListFields[Row]) buildKeysetSQL(
	order []orderTerm,
	cursors []corecrud.CursorValue,
	args []any,
) (string, []any) {
	alts := make([]string, 0, len(order))
	var outArgs []any
	for i, term := range order {
		conj := make([]string, 0, i+1)
		var conjArgs []any
		for prev := range i {
			s, a := fields.cursorTermSQL(order[prev], cursors[prev], args[prev], corecrud.FilterOperatorEqual)
			conj = append(conj, s)
			conjArgs = append(conjArgs, a...)
		}
		op := corecrud.FilterOperatorGreater
		if term.direction == corecrud.OrderDescending {
			op = corecrud.FilterOperatorLess
		}
		s, a := fields.cursorTermSQL(term, cursors[i], args[i], op)
		if s == "0 = 1" {
			continue
		}
		conj = append(conj, s)
		conjArgs = append(conjArgs, a...)
		alts = append(alts, "("+strings.Join(conj, " AND ")+")")
		outArgs = append(outArgs, conjArgs...)
	}
	if len(alts) == 0 {
		return "0 = 1", nil
	}
	return strings.Join(alts, " OR "), outArgs
}

func (fields *ListFields[Row]) cursorTermSQL(
	term orderTerm,
	cv corecrud.CursorValue,
	arg any,
	op corecrud.FilterOperator,
) (string, []any) {
	col := fields.orderByKey[term.key]
	if !col.nullable {
		return fmt.Sprintf("%s %s ?", col.column, sqlOperator(op)), []any{arg}
	}
	if op == corecrud.FilterOperatorEqual {
		if cv.IsNull() {
			return col.column + " IS NULL", nil
		}
		return fmt.Sprintf("(%s IS NOT NULL AND %s = ?)", col.column, col.column), []any{arg}
	}
	if cv.IsNull() {
		return "0 = 1", nil
	}
	return fmt.Sprintf("(%s IS NULL OR (%s IS NOT NULL AND %s %s ?))", col.column, col.column, col.column, sqlOperator(op)), []any{arg}
}

func (fields *ListFields[Row]) extractCursor(row Row, order []orderTerm) ([]*crudpb.CursorValue, error) {
	rv := reflect.ValueOf(row)
	out := make([]*crudpb.CursorValue, len(order))
	for i, term := range order {
		col := fields.orderByKey[term.key]
		raw, isNull, err := col.extractRow(rv)
		if err != nil {
			return nil, corecrud.InternalError("page_token", "extract cursor %q: %v", col.column, err)
		}
		if isNull {
			out[i] = &crudpb.CursorValue{
				Value: &crudpb.CursorValue_NullValue{NullValue: structpb.NullValue_NULL_VALUE},
			}
			continue
		}
		if col.rawToCursor != nil {
			raw, err = col.rawToCursor(raw)
			if err != nil {
				return nil, corecrud.InternalError("page_token", "convert cursor %q: %v", col.column, err)
			}
		}
		cv, err := rawToCursorValue(col.logicalType, raw)
		if err != nil {
			return nil, corecrud.InternalError("page_token", "encode cursor %q: %v", col.column, err)
		}
		out[i] = cv
	}
	return out, nil
}

func rawToCursorValue(lt corecrud.LogicalType, raw any) (*crudpb.CursorValue, error) {
	switch lt {
	case corecrud.LogicalString:
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("expected string, got %T", raw)
		}
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_StringValue{StringValue: s}}, nil
	case corecrud.LogicalBool:
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("expected bool, got %T", raw)
		}
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_BoolValue{BoolValue: b}}, nil
	case corecrud.LogicalEnum, corecrud.LogicalInt32, corecrud.LogicalInt64:
		v, err := coerceInt64(raw)
		if err != nil {
			return nil, err
		}
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_Int64Value{Int64Value: v}}, nil
	case corecrud.LogicalUint32, corecrud.LogicalUint64:
		v, err := coerceUint64(raw)
		if err != nil {
			return nil, err
		}
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_Uint64Value{Uint64Value: v}}, nil
	case corecrud.LogicalFloat32, corecrud.LogicalFloat64:
		v, err := coerceFloat64(raw)
		if err != nil {
			return nil, err
		}
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_DoubleValue{DoubleValue: v}}, nil
	case corecrud.LogicalBytes:
		b, ok := raw.([]byte)
		if !ok {
			return nil, fmt.Errorf("expected []byte, got %T", raw)
		}
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_BytesValue{BytesValue: slices.Clone(b)}}, nil
	case corecrud.LogicalTimestamp:
		t, ok := raw.(time.Time)
		if !ok {
			return nil, fmt.Errorf("expected time.Time, got %T", raw)
		}
		ts := timestamppb.New(t.UTC())
		if err := ts.CheckValid(); err != nil {
			return nil, err
		}
		_, offset := t.Zone()
		if offset%60 != 0 {
			offset = 0
		}
		return &crudpb.CursorValue{
			Value:                  &crudpb.CursorValue_TimestampValue{TimestampValue: ts},
			TimestampOffsetSeconds: int32(offset),
		}, nil
	default:
		return nil, fmt.Errorf("unsupported logical type %q", lt)
	}
}
