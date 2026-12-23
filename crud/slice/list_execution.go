package slice

import (
	"bytes"
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	corecrud "github.com/Servora-Kit/servora/crud"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type extractedValue struct {
	null        bool
	logicalType corecrud.LogicalType
	strVal      string
	boolVal     bool
	intVal      int64
	uintVal     uint64
	floatVal    float64
	bytesVal    []byte
	timeVal     time.Time
	durVal      *durationpb.Duration
	strSlice    []string
	boolSlice   []bool
	intSlice    []int64
	uintSlice   []uint64
}

// List evaluates filter, deterministic NULLS LAST sort, keyset cursor pagination, skip, and total count on items.
// The caller's items slice is never mutated.
func List[T any](
	items []T,
	query corecrud.ListQuery,
	fields *ListFields[T],
	scopeFingerprint []byte,
) (corecrud.ListResult[T], error) {
	if fields == nil {
		return corecrud.ListResult[T]{}, corecrud.InternalError("list_fields", "slice list fields is nil")
	}
	if query.Skip() > int64(math.MaxInt) {
		return corecrud.ListResult[T]{}, corecrud.InvalidFieldValue("skip", "exceeds platform int range")
	}

	if err := fields.validateFilter(query.Filter()); err != nil {
		return corecrud.ListResult[T]{}, err
	}
	order, err := fields.resolveOrder(query.OrderBy())
	if err != nil {
		return corecrud.ListResult[T]{}, err
	}

	fingerprintTerms := make([]corecrud.FingerprintOrderTerm, len(order))
	cursorSpecs := make([]corecrud.CursorSpec, len(order))
	for i, term := range order {
		fingerprintTerms[i] = corecrud.FingerprintOrderTerm{
			Key:         term.key,
			FieldPath:   term.fieldPath,
			ProfileID:   term.profileID,
			LogicalType: term.logicalType,
			Direction:   term.direction,
			Nullable:    term.nullable,
		}
		cursorSpecs[i] = corecrud.CursorSpec{
			Key:         term.key,
			LogicalType: term.logicalType,
			Nullable:    term.nullable,
		}
	}

	fingerprint := corecrud.ComputeContextFingerprint(corecrud.ContextFingerprintInput{
		ResourceType:     query.ResourceType(),
		Collection:       query.Collection(),
		Filter:           query.Filter().String(),
		Order:            fingerprintTerms,
		ScopeFingerprint: slices.Clone(scopeFingerprint),
	})

	var cursor []extractedValue
	if payload := query.PageTokenPayload(); payload != nil {
		validated, valErr := corecrud.ValidatePageTokenPayload(payload, fingerprint, cursorSpecs)
		if valErr != nil {
			return corecrud.ListResult[T]{}, valErr
		}
		cursor = make([]extractedValue, len(validated))
		for i, cv := range validated {
			cursor[i] = cursorToExtracted(cv)
		}
	}

	type indexedItem struct {
		item T
		keys []extractedValue
	}

	filtered := make([]indexedItem, 0, len(items))
	hasFilter := !query.Filter().Empty()
	rootFilter := query.Filter().Root()

	for _, item := range items {
		if hasFilter {
			matched, evalErr := fields.evalFilterNode(item, rootFilter)
			if evalErr != nil {
				return corecrud.ListResult[T]{}, evalErr
			}
			if !matched {
				continue
			}
		}
		keys := make([]extractedValue, len(order))
		for i, term := range order {
			binding := fields.orderByKey[term.key]
			val, extErr := binding.extract(item)
			if extErr != nil {
				return corecrud.ListResult[T]{}, corecrud.InternalError(term.key, "extract order value: %v", extErr)
			}
			keys[i] = val
		}
		filtered = append(filtered, indexedItem{item: item, keys: keys})
	}

	var totalSize *int64
	if query.IncludeTotal() {
		total := int64(len(filtered))
		totalSize = &total
	}

	slices.SortStableFunc(filtered, func(a, b indexedItem) int {
		for i, term := range order {
			if c := compareExtracted(a.keys[i], b.keys[i], term.direction); c != 0 {
				return c
			}
		}
		return 0
	})

	if len(cursor) > 0 {
		start := 0
		for start < len(filtered) {
			if isAfterCursor(filtered[start].keys, cursor, order) {
				break
			}
			start++
		}
		filtered = filtered[start:]
	}

	skip := int(query.Skip())
	if skip >= len(filtered) {
		return corecrud.NewListResult(query, []T{}, "", totalSize)
	}
	filtered = filtered[skip:]

	pageSize := int(query.PageSize())
	hasNext := len(filtered) > pageSize
	if hasNext {
		filtered = filtered[:pageSize]
	}

	pageItems := make([]T, len(filtered))
	for i, entry := range filtered {
		pageItems[i] = entry.item
	}

	var nextPageToken string
	if hasNext {
		lastKeys := filtered[len(filtered)-1].keys
		cursorValues := make([]*crudpb.CursorValue, len(lastKeys))
		for i, val := range lastKeys {
			cv, encErr := encodeCursorValue(val)
			if encErr != nil {
				return corecrud.ListResult[T]{}, encErr
			}
			cursorValues[i] = cv
		}
		nextPageToken, err = query.EncodePageToken(fingerprint, cursorValues)
		if err != nil {
			return corecrud.ListResult[T]{}, err
		}
	}

	return corecrud.NewListResult(query, pageItems, nextPageToken, totalSize)
}

func (fields *ListFields[T]) validateFilter(filter corecrud.FilterExpression) error {
	if filter.Empty() {
		return nil
	}
	return fields.validateFilterNode(filter.Root())
}

func (fields *ListFields[T]) validateFilterNode(node corecrud.FilterNode) error {
	switch node.Kind() {
	case corecrud.FilterNodeAnd, corecrud.FilterNodeOr:
		for _, child := range node.Children() {
			if err := fields.validateFilterNode(child); err != nil {
				return err
			}
		}
		return nil
	case corecrud.FilterNodeComparison, corecrud.FilterNodeHas:
		field, _ := node.Field()
		binding, ok := fields.filterByPath[field.Path()]
		if !ok {
			return corecrud.InvalidFilter("filter", "field %q is not filterable", field.Path())
		}
		if node.Kind() == corecrud.FilterNodeHas && !binding.isList {
			return corecrud.InvalidFilter("filter", "field %q does not support contains operator", field.Path())
		}
		if node.Value().Kind() == corecrud.FilterValueNull && !binding.nullable {
			return corecrud.InvalidFilter("filter", "field %q is not nullable", field.Path())
		}
		return nil
	default:
		return corecrud.InvalidFilter("filter", "unsupported filter node kind %d", node.Kind())
	}
}

func (fields *ListFields[T]) resolveOrder(orderExpr corecrud.OrderExpression) ([]orderTerm, error) {
	var resolved []orderTerm
	seenKeys := make(map[string]struct{})

	if !orderExpr.Empty() {
		for _, term := range orderExpr.Terms() {
			path := term.Field().Path()
			binding, ok := fields.orderByPath[path]
			if !ok {
				return nil, corecrud.InvalidOrderBy("order_by", "field %q is not orderable", path)
			}
			if _, dup := seenKeys[binding.key]; dup {
				continue
			}
			seenKeys[binding.key] = struct{}{}
			resolved = append(resolved, orderTerm{
				key:         binding.key,
				fieldPath:   binding.path,
				profileID:   binding.profileID,
				logicalType: binding.logicalType,
				direction:   term.Direction(),
				nullable:    binding.nullable,
			})
		}
	} else {
		for _, def := range fields.defaults {
			if _, dup := seenKeys[def.key]; dup {
				continue
			}
			seenKeys[def.key] = struct{}{}
			resolved = append(resolved, def)
		}
	}

	for _, ck := range fields.cursorKeys {
		if _, dup := seenKeys[ck.key]; dup {
			continue
		}
		seenKeys[ck.key] = struct{}{}
		resolved = append(resolved, ck)
	}
	return resolved, nil
}

func (fields *ListFields[T]) evalFilterNode(item T, node corecrud.FilterNode) (bool, error) {
	switch node.Kind() {
	case corecrud.FilterNodeAnd:
		for _, child := range node.Children() {
			ok, err := fields.evalFilterNode(item, child)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	case corecrud.FilterNodeOr:
		for _, child := range node.Children() {
			ok, err := fields.evalFilterNode(item, child)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	case corecrud.FilterNodeHas:
		field, _ := node.Field()
		binding := fields.filterByPath[field.Path()]
		val, err := binding.extract(item)
		if err != nil {
			return false, corecrud.InternalError(field.Path(), "extract filter value: %v", err)
		}
		return evalHas(val, node.Value()), nil
	case corecrud.FilterNodeComparison:
		field, _ := node.Field()
		binding := fields.filterByPath[field.Path()]
		val, err := binding.extract(item)
		if err != nil {
			return false, corecrud.InternalError(field.Path(), "extract filter value: %v", err)
		}
		return evalComparison(val, node.Operator(), node.Value()), nil
	default:
		return false, corecrud.InvalidFilter("filter", "unsupported filter node")
	}
}

func evalHas(val extractedValue, literal corecrud.FilterValue) bool {
	switch literal.Kind() {
	case corecrud.FilterValueString:
		match, ok := literal.StringMatch()
		if !ok {
			return false
		}
		return slices.Contains(val.strSlice, match.Literal())
	case corecrud.FilterValueBool:
		v, _ := literal.BoolValue()
		return slices.Contains(val.boolSlice, v)
	case corecrud.FilterValueInt64:
		v, _ := literal.Int64Value()
		return slices.Contains(val.intSlice, v)
	case corecrud.FilterValueEnum:
		v, _ := literal.EnumNumber()
		return slices.Contains(val.intSlice, int64(v))
	case corecrud.FilterValueUint64:
		v, _ := literal.Uint64Value()
		return slices.Contains(val.uintSlice, v)
	default:
		return false
	}
}

func evalComparison(val extractedValue, op corecrud.FilterOperator, literal corecrud.FilterValue) bool {
	if literal.Kind() == corecrud.FilterValueNull {
		switch op {
		case corecrud.FilterOperatorEqual:
			return val.null
		case corecrud.FilterOperatorNotEqual:
			return !val.null
		default:
			return false
		}
	}
	if val.null {
		return false
	}

	if literal.Kind() == corecrud.FilterValueString {
		match, ok := literal.StringMatch()
		if !ok {
			return false
		}
		switch match.Kind() {
		case corecrud.StringMatchPrefix:
			matched := strings.HasPrefix(val.strVal, match.Literal())
			if op == corecrud.FilterOperatorNotEqual {
				return !matched
			}
			return op == corecrud.FilterOperatorEqual && matched
		case corecrud.StringMatchSuffix:
			matched := strings.HasSuffix(val.strVal, match.Literal())
			if op == corecrud.FilterOperatorNotEqual {
				return !matched
			}
			return op == corecrud.FilterOperatorEqual && matched
		case corecrud.StringMatchContains:
			matched := strings.Contains(val.strVal, match.Literal())
			if op == corecrud.FilterOperatorNotEqual {
				return !matched
			}
			return op == corecrud.FilterOperatorEqual && matched
		}
		return applyCompareOp(strings.Compare(val.strVal, match.Literal()), op)
	}

	switch literal.Kind() {
	case corecrud.FilterValueBool:
		rhs, _ := literal.BoolValue()
		return applyCompareOp(compareBool(val.boolVal, rhs), op)
	case corecrud.FilterValueEnum:
		rhs, _ := literal.EnumNumber()
		return applyCompareOp(cmp.Compare(val.intVal, int64(rhs)), op)
	case corecrud.FilterValueInt64:
		rhs, _ := literal.Int64Value()
		return applyCompareOp(cmp.Compare(val.intVal, rhs), op)
	case corecrud.FilterValueUint64:
		rhs, _ := literal.Uint64Value()
		return applyCompareOp(cmp.Compare(val.uintVal, rhs), op)
	case corecrud.FilterValueDouble:
		rhs, _ := literal.DoubleValue()
		return applyCompareOp(cmp.Compare(val.floatVal, rhs), op)
	case corecrud.FilterValueTimestamp:
		rhs, _ := literal.TimestampValue()
		return applyCompareOp(val.timeVal.Compare(rhs), op)
	case corecrud.FilterValueDuration:
		rhs, _ := literal.DurationValue()
		return applyCompareOp(compareDuration(val.durVal, rhs), op)
	default:
		return false
	}
}

func applyCompareOp(c int, op corecrud.FilterOperator) bool {
	switch op {
	case corecrud.FilterOperatorEqual:
		return c == 0
	case corecrud.FilterOperatorNotEqual:
		return c != 0
	case corecrud.FilterOperatorLess:
		return c < 0
	case corecrud.FilterOperatorLessEqual:
		return c <= 0
	case corecrud.FilterOperatorGreater:
		return c > 0
	case corecrud.FilterOperatorGreaterEqual:
		return c >= 0
	default:
		return false
	}
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a && b:
		return -1
	default:
		return 1
	}
}

func compareDuration(a, b *durationpb.Duration) int {
	return cmp.Or(
		cmp.Compare(a.GetSeconds(), b.GetSeconds()),
		cmp.Compare(a.GetNanos(), b.GetNanos()),
	)
}

func compareExtracted(a, b extractedValue, dir corecrud.OrderDirection) int {
	if a.null && b.null {
		return 0
	}
	if a.null {
		return 1 // NULLS LAST in both ASC and DESC
	}
	if b.null {
		return -1
	}

	var c int
	switch a.logicalType {
	case corecrud.LogicalString:
		c = strings.Compare(a.strVal, b.strVal)
	case corecrud.LogicalBool:
		c = compareBool(a.boolVal, b.boolVal)
	case corecrud.LogicalEnum, corecrud.LogicalInt32, corecrud.LogicalInt64:
		c = cmp.Compare(a.intVal, b.intVal)
	case corecrud.LogicalUint32, corecrud.LogicalUint64:
		c = cmp.Compare(a.uintVal, b.uintVal)
	case corecrud.LogicalFloat32, corecrud.LogicalFloat64:
		c = cmp.Compare(a.floatVal, b.floatVal)
	case corecrud.LogicalBytes:
		c = bytes.Compare(a.bytesVal, b.bytesVal)
	case corecrud.LogicalTimestamp:
		c = a.timeVal.Compare(b.timeVal)
	case corecrud.LogicalDuration:
		c = compareDuration(a.durVal, b.durVal)
	}
	if dir == corecrud.OrderDescending {
		return -c
	}
	return c
}

func isAfterCursor(keys, cursor []extractedValue, order []orderTerm) bool {
	for i, term := range order {
		c := compareExtracted(keys[i], cursor[i], term.direction)
		if c < 0 {
			return false
		}
		if c > 0 {
			return true
		}
	}
	return false
}

func cursorToExtracted(cv corecrud.CursorValue) extractedValue {
	lt := cv.LogicalType()
	if cv.IsNull() {
		return extractedValue{logicalType: lt, null: true}
	}
	ev := extractedValue{logicalType: lt}
	switch lt {
	case corecrud.LogicalString:
		ev.strVal, _ = cv.StringValue()
	case corecrud.LogicalBool:
		ev.boolVal, _ = cv.BoolValue()
	case corecrud.LogicalEnum, corecrud.LogicalInt32, corecrud.LogicalInt64:
		ev.intVal, _ = cv.Int64Value()
	case corecrud.LogicalUint32, corecrud.LogicalUint64:
		ev.uintVal, _ = cv.Uint64Value()
	case corecrud.LogicalFloat32, corecrud.LogicalFloat64:
		ev.floatVal, _ = cv.DoubleValue()
	case corecrud.LogicalBytes:
		ev.bytesVal, _ = cv.BytesValue()
	case corecrud.LogicalTimestamp:
		ev.timeVal, _ = cv.TimestampValue()
	case corecrud.LogicalDuration:
		ev.durVal, _ = cv.DurationValue()
	}
	return ev
}

func encodeCursorValue(val extractedValue) (*crudpb.CursorValue, error) {
	if val.null {
		return &crudpb.CursorValue{
			Value: &crudpb.CursorValue_NullValue{NullValue: structpb.NullValue_NULL_VALUE},
		}, nil
	}
	switch val.logicalType {
	case corecrud.LogicalString:
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_StringValue{StringValue: val.strVal}}, nil
	case corecrud.LogicalBool:
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_BoolValue{BoolValue: val.boolVal}}, nil
	case corecrud.LogicalEnum, corecrud.LogicalInt32, corecrud.LogicalInt64:
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_Int64Value{Int64Value: val.intVal}}, nil
	case corecrud.LogicalUint32, corecrud.LogicalUint64:
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_Uint64Value{Uint64Value: val.uintVal}}, nil
	case corecrud.LogicalFloat32, corecrud.LogicalFloat64:
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_DoubleValue{DoubleValue: val.floatVal}}, nil
	case corecrud.LogicalBytes:
		return &crudpb.CursorValue{Value: &crudpb.CursorValue_BytesValue{BytesValue: slices.Clone(val.bytesVal)}}, nil
	case corecrud.LogicalTimestamp:
		ts := timestamppb.New(val.timeVal.UTC())
		if err := ts.CheckValid(); err != nil {
			return nil, corecrud.InternalError("page_token", "invalid timestamp cursor: %v", err)
		}
		_, offset := val.timeVal.Zone()
		if offset%60 != 0 {
			offset = 0
		}
		return &crudpb.CursorValue{
			Value:                  &crudpb.CursorValue_TimestampValue{TimestampValue: ts},
			TimestampOffsetSeconds: int32(offset),
		}, nil
	case corecrud.LogicalDuration:
		if val.durVal == nil {
			return nil, corecrud.InternalError("page_token", "duration cursor value is nil")
		}
		return &crudpb.CursorValue{
			Value: &crudpb.CursorValue_DurationValue{
				DurationValue: &durationpb.Duration{Seconds: val.durVal.GetSeconds(), Nanos: val.durVal.GetNanos()},
			},
		}, nil
	default:
		return nil, corecrud.InternalError("page_token", "unsupported cursor logical type %q", val.logicalType)
	}
}
