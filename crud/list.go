package crud

import (
	"crypto/sha256"
	"slices"
	"strings"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	"google.golang.org/protobuf/proto"
)

const (
	filterMaxBytes     = 8 * 1024
	filterMaxNodes     = 128
	filterMaxDepth     = 8
	filterMaxORTerms   = 64
	orderMaxBytes      = 2 * 1024
	orderMaxTerms      = 8
	defaultPageSize    = int32(50)
	defaultMaxPageSize = int32(1000)
)

// ListInput contains standard List request fields before parsing.
type ListInput struct {
	Collection   string
	PageSize     int32
	PageToken    string
	Skip         int64
	Filter       string
	OrderBy      string
	IncludeTotal bool
}

// ListQuery contains validated pagination, filter, and order_by parameters.
type ListQuery struct {
	resourceType string
	collection   string
	pageSize     int32
	pageToken    *crudpb.PageTokenPayload
	skip         int64
	filter       FilterExpression
	orderBy      OrderExpression
	includeTotal bool
	codec        PageTokenCodec
}

// PrepareList applies resolved pagination settings and parses typed filter and order_by expressions.
func (p *ResourcePlan[R]) PrepareList(input ListInput) (ListQuery, error) {
	pageSize := input.PageSize
	switch {
	case pageSize < 0:
		return ListQuery{}, InvalidFieldValue("page_size", "must be non-negative")
	case pageSize == 0:
		pageSize = p.defaultPageSize
	case pageSize > p.maxPageSize:
		pageSize = p.maxPageSize
	}
	if input.Skip < 0 {
		return ListQuery{}, InvalidFieldValue("skip", "must be non-negative")
	}

	var pageToken *crudpb.PageTokenPayload
	if input.PageToken != "" {
		decoded, err := p.codec.Decode(input.PageToken)
		if err != nil {
			return ListQuery{}, InvalidPageToken("page_token", "%v", err)
		}
		if decoded == nil {
			return ListQuery{}, InvalidPageToken("page_token", "codec returned a nil payload")
		}
		pageToken = proto.CloneOf(decoded)
	}

	if len(input.Filter) > filterMaxBytes {
		return ListQuery{}, InvalidFilter("filter", "byte limit %d exceeded", filterMaxBytes)
	}
	filter, err := parseFilter(input.Filter, p)
	if err != nil {
		return ListQuery{}, InvalidFilter("filter", "%v", err)
	}
	if !filter.Empty() {
		if filter.NodeCount() > filterMaxNodes {
			return ListQuery{}, InvalidFilter("filter", "node limit %d exceeded", filterMaxNodes)
		}
		if filter.Depth() > filterMaxDepth {
			return ListQuery{}, InvalidFilter("filter", "depth limit %d exceeded", filterMaxDepth)
		}
		if filter.ORTerms() > filterMaxORTerms {
			return ListQuery{}, InvalidFilter("filter", "OR term limit %d exceeded", filterMaxORTerms)
		}
	}

	if len(input.OrderBy) > orderMaxBytes {
		return ListQuery{}, InvalidOrderBy("order_by", "byte limit %d exceeded", orderMaxBytes)
	}
	var orderBy OrderExpression
	if strings.TrimSpace(input.OrderBy) != "" {
		orderBy, err = parseOrderBy(input.OrderBy, p)
		if err != nil {
			return ListQuery{}, InvalidOrderBy("order_by", "%v", err)
		}
		if orderBy.TermCount() > orderMaxTerms {
			return ListQuery{}, InvalidOrderBy("order_by", "term limit %d exceeded", orderMaxTerms)
		}
	}

	return ListQuery{
		resourceType: p.resourceType,
		collection:   input.Collection,
		pageSize:     pageSize,
		pageToken:    pageToken,
		skip:         input.Skip,
		filter:       filter,
		orderBy:      orderBy,
		includeTotal: input.IncludeTotal,
		codec:        p.codec,
	}, nil
}

// ResourceType returns the resource type associated with the query.
func (query ListQuery) ResourceType() string { return query.resourceType }

// Collection returns the normalized collection target input.
func (query ListQuery) Collection() string { return query.collection }

// PageSize returns the resolved page size.
func (query ListQuery) PageSize() int32 { return query.pageSize }

// Skip returns the requested resource offset after any page token cursor.
func (query ListQuery) Skip() int64 { return query.skip }

// IncludeTotal reports whether Count was requested.
func (query ListQuery) IncludeTotal() bool { return query.includeTotal }

// PageTokenPayload returns a clone of the decoded payload, or nil when no token was supplied.
func (query ListQuery) PageTokenPayload() *crudpb.PageTokenPayload {
	return proto.CloneOf(query.pageToken)
}

// Filter returns the parsed backend-neutral filter.
func (query ListQuery) Filter() FilterExpression { return query.filter }

// OrderBy returns the parsed client order expression.
func (query ListQuery) OrderBy() OrderExpression { return query.orderBy }

// EncodePageToken serializes a continuation cursor with the same codec used by PrepareList.
func (query ListQuery) EncodePageToken(
	fingerprint [sha256.Size]byte,
	cursor []*crudpb.CursorValue,
) (string, error) {
	if query.codec == nil {
		return "", InternalError("page_token", "query codec is nil")
	}
	values := make([]*crudpb.CursorValue, len(cursor))
	for index, value := range cursor {
		if value == nil || value.GetValue() == nil {
			return "", InternalError("page_token", "cursor[%d] is nil or unset", index)
		}
		values[index] = proto.CloneOf(value)
	}
	payload := &crudpb.PageTokenPayload{
		Version:            CurrentPageTokenVersion,
		ContextFingerprint: slices.Clone(fingerprint[:]),
		Cursor:             values,
	}
	token, err := query.codec.Encode(payload)
	if err != nil {
		return "", InternalError("page_token", "encode continuation token: %v", err)
	}
	if token == "" {
		return "", InternalError("page_token", "codec returned an empty continuation token")
	}
	return token, nil
}

// ListResult holds one page of items together with continuation and optional count metadata.
type ListResult[T any] struct {
	items         []T
	nextPageToken string
	totalSize     int64
	hasTotalSize  bool
}

// NewListResult enforces consistency between include_total and total_size presence.
func NewListResult[T any](
	query ListQuery,
	items []T,
	nextPageToken string,
	totalSize *int64,
) (ListResult[T], error) {
	if query.includeTotal && totalSize == nil {
		return ListResult[T]{}, InternalError("total_size", "include_total requested but Count result is absent")
	}
	if !query.includeTotal && totalSize != nil {
		return ListResult[T]{}, InternalError("total_size", "Count result is present when include_total is false")
	}
	result := ListResult[T]{
		items:         slices.Clone(items),
		nextPageToken: nextPageToken,
	}
	if totalSize != nil {
		if *totalSize < 0 {
			return ListResult[T]{}, InternalError("total_size", "Count returned negative value %d", *totalSize)
		}
		result.totalSize = *totalSize
		result.hasTotalSize = true
	}
	return result, nil
}

// MapListResult projects page items into a new element type while preserving continuation and count metadata.
func MapListResult[S, D any](source ListResult[S], items []D) ListResult[D] {
	return ListResult[D]{
		items:         slices.Clone(items),
		nextPageToken: source.nextPageToken,
		totalSize:     source.totalSize,
		hasTotalSize:  source.hasTotalSize,
	}
}

// Items returns a shallow slice copy of the page items.
func (result ListResult[T]) Items() []T { return slices.Clone(result.items) }

// NextPageToken returns the opaque continuation token, or empty on the last page.
func (result ListResult[T]) NextPageToken() string { return result.nextPageToken }

// TotalSize returns the total count and whether it was computed.
func (result ListResult[T]) TotalSize() (int64, bool) {
	return result.totalSize, result.hasTotalSize
}

// TotalSizePtr returns a pointer to the total count, or nil when include_total was false.
func (result ListResult[T]) TotalSizePtr() *int64 {
	if !result.hasTotalSize {
		return nil
	}
	v := result.totalSize
	return &v
}
