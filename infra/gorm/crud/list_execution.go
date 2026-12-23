package crud

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	corecrud "github.com/Servora-Kit/servora/crud"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/gorm"
)

// List resolves query against fields and executes optional Count and keyset-paginated Find on db.
// Callers should scope db (Model/Table/Where tenant constraints) before calling List.
func List[PO any](
	ctx context.Context,
	db *gorm.DB,
	query corecrud.ListQuery,
	fields *ListFields[PO],
	scopeFingerprint []byte,
) (corecrud.ListResult[PO], error) {
	if db == nil {
		return corecrud.ListResult[PO]{}, corecrud.InternalError("db", "gorm db is nil")
	}
	if fields == nil {
		return corecrud.ListResult[PO]{}, corecrud.InternalError("list_fields", "gorm list fields is nil")
	}
	if query.Skip() > int64(math.MaxInt) {
		return corecrud.ListResult[PO]{}, corecrud.InvalidFieldValue("skip", "exceeds platform int range")
	}

	var filterSQL string
	var filterArgs []any
	if !query.Filter().Empty() {
		var err error
		filterSQL, filterArgs, err = fields.compileFilterNode(query.Filter().Root())
		if err != nil {
			return corecrud.ListResult[PO]{}, err
		}
	}

	order, err := fields.resolveOrder(query.OrderBy())
	if err != nil {
		return corecrud.ListResult[PO]{}, err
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
			return corecrud.ListResult[PO]{}, valErr
		}
		sqlArgs := make([]any, len(validated))
		for i, term := range order {
			col := fields.orderByKey[term.key]
			arg, convErr := col.cursorSQLArg(validated[i])
			if convErr != nil {
				return corecrud.ListResult[PO]{}, corecrud.InvalidPageToken("page_token", "cursor[%d]: %v", i, convErr)
			}
			sqlArgs[i] = arg
		}
		cursorSQL, cursorArgs = fields.buildKeysetSQL(order, validated, sqlArgs)
	}

	base := db.WithContext(ctx).Session(&gorm.Session{})
	if filterSQL != "" {
		base = base.Where("("+filterSQL+")", filterArgs...)
	}

	var totalSize *int64
	if query.IncludeTotal() {
		var count int64
		if err := base.Session(&gorm.Session{}).Count(&count).Error; err != nil {
			return corecrud.ListResult[PO]{}, err
		}
		totalSize = &count
	}

	pageDB := base.Session(&gorm.Session{})
	if cursorSQL != "" {
		pageDB = pageDB.Where("("+cursorSQL+")", cursorArgs...)
	}
	for _, term := range order {
		col := fields.orderByKey[term.key]
		if col.nullable {
			pageDB = pageDB.Order(fmt.Sprintf("CASE WHEN %s IS NULL THEN 1 ELSE 0 END", col.column))
		}
		if term.direction == corecrud.OrderDescending {
			pageDB = pageDB.Order(col.column + " DESC")
		} else {
			pageDB = pageDB.Order(col.column + " ASC")
		}
	}
	if query.Skip() > 0 {
		pageDB = pageDB.Offset(int(query.Skip()))
	}
	pageDB = pageDB.Limit(int(query.PageSize()) + 1)

	var items []PO
	if err := pageDB.Find(&items).Error; err != nil {
		return corecrud.ListResult[PO]{}, err
	}

	pageSize := int(query.PageSize())
	hasNext := len(items) > pageSize
	if hasNext {
		items = items[:pageSize]
	}

	var nextPageToken string
	if hasNext {
		cursorVals, err := fields.extractCursor(items[len(items)-1], order)
		if err != nil {
			return corecrud.ListResult[PO]{}, err
		}
		nextPageToken, err = query.EncodePageToken(fingerprint, cursorVals)
		if err != nil {
			return corecrud.ListResult[PO]{}, err
		}
	}

	return corecrud.NewListResult(query, items, nextPageToken, totalSize)
}

func (fields *ListFields[PO]) resolveOrder(orderExpr corecrud.OrderExpression) ([]orderTerm, error) {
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

func (fields *ListFields[PO]) compileFilterNode(node corecrud.FilterNode) (string, []any, error) {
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
		return col + ` NOT LIKE ? ESCAPE '\'`
	}
	return col + ` LIKE ? ESCAPE '\'`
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

func (fields *ListFields[PO]) buildKeysetSQL(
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

func (fields *ListFields[PO]) cursorTermSQL(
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

func (fields *ListFields[PO]) extractCursor(po PO, order []orderTerm) ([]*crudpb.CursorValue, error) {
	rv := reflect.ValueOf(po)
	out := make([]*crudpb.CursorValue, len(order))
	for i, term := range order {
		col := fields.orderByKey[term.key]
		raw, isNull, err := col.extractPO(rv)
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
