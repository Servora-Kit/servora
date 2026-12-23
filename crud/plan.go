// Package crud 提供存储无关的 AIP 标准资源生命周期处理：
// ResourcePlan、List 查询预处理、FieldMask 归一、分页令牌编解码与响应清理。
package crud

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	kratoserrors "github.com/go-kratos/kratos/v3/errors"
	"go.einride.tech/aip/resourcename"
	annotations "google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// FieldPath is implemented by generated typed resource field identities.
type FieldPath interface {
	String() string
	Descriptor() protoreflect.FieldDescriptor
}

type errorConstructor func(string, ...any) *kratoserrors.Error

// InvalidResourceName constructs an INVALID_RESOURCE_NAME protocol error.
func InvalidResourceName(path, format string, args ...any) error {
	return newFrameworkError(crudpb.ErrorCrudErrorReasonInvalidResourceName, path, format, args...)
}

// InvalidPageToken constructs an INVALID_PAGE_TOKEN protocol error.
func InvalidPageToken(path, format string, args ...any) error {
	return newFrameworkError(crudpb.ErrorCrudErrorReasonInvalidPageToken, path, format, args...)
}

// InvalidFilter constructs an INVALID_FILTER protocol error.
func InvalidFilter(path, format string, args ...any) error {
	return newFrameworkError(crudpb.ErrorCrudErrorReasonInvalidFilter, path, format, args...)
}

// InvalidOrderBy constructs an INVALID_ORDER_BY protocol error.
func InvalidOrderBy(path, format string, args ...any) error {
	return newFrameworkError(crudpb.ErrorCrudErrorReasonInvalidOrderBy, path, format, args...)
}

// InvalidFieldMask constructs an INVALID_FIELD_MASK protocol error.
func InvalidFieldMask(path, format string, args ...any) error {
	return newFrameworkError(crudpb.ErrorCrudErrorReasonInvalidFieldMask, path, format, args...)
}

// InvalidFieldValue constructs an INVALID_FIELD_VALUE protocol error.
func InvalidFieldValue(path, format string, args ...any) error {
	return newFrameworkError(crudpb.ErrorCrudErrorReasonInvalidFieldValue, path, format, args...)
}

// InternalError constructs an INTERNAL CRUD framework error.
func InternalError(path, format string, args ...any) error {
	return newFrameworkError(crudpb.ErrorCrudErrorReasonInternal, path, format, args...)
}

func newFrameworkError(constructor errorConstructor, path, format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	switch {
	case path == "":
	case message == "":
		message = path
	default:
		message = path + ": " + message
	}
	return constructor("%s", message)
}

type planConfig struct {
	defaultPageSize int32
	maxPageSize     int32
	codec           PageTokenCodec
}

// PlanOption configures optional pagination settings on a ResourcePlan.
type PlanOption func(*planConfig) error

// WithPageSize overrides the default and maximum page sizes for PrepareList.
func WithPageSize(defaultSize, maxSize int32) PlanOption {
	return func(cfg *planConfig) error {
		if defaultSize <= 0 {
			return fmt.Errorf("crud: default page size must be positive, got %d", defaultSize)
		}
		if maxSize <= 0 {
			return fmt.Errorf("crud: maximum page size must be positive, got %d", maxSize)
		}
		if defaultSize > maxSize {
			return fmt.Errorf("crud: default page size %d exceeds maximum %d", defaultSize, maxSize)
		}
		cfg.defaultPageSize = defaultSize
		cfg.maxPageSize = maxSize
		return nil
	}
}

// WithPageTokenCodec replaces the default unsigned page-token transport.
func WithPageTokenCodec(codec PageTokenCodec) PlanOption {
	return func(cfg *planConfig) error {
		if codec == nil {
			return fmt.Errorf("crud: page token codec is nil")
		}
		if v := reflect.ValueOf(codec); v.Kind() == reflect.Pointer && v.IsNil() {
			return fmt.Errorf("crud: page token codec is nil")
		}
		cfg.codec = codec
		return nil
	}
}

// ResourcePlan is the immutable runtime description of one AIP resource.
type ResourcePlan[R proto.Message] struct {
	descriptor      protoreflect.MessageDescriptor
	resourceType    string
	patterns        []string
	namePatterns    []compiledNamePattern
	identifier      protoreflect.FieldDescriptor
	fields          map[string]FieldPlan
	writablePaths   []string
	queryablePaths  []string
	defaultPageSize int32
	maxPageSize     int32
	codec           PageTokenCodec
}

// FieldPlan describes one canonical field path in a resource plan.
type FieldPlan struct {
	path       string
	descriptor protoreflect.FieldDescriptor
	behaviors  map[annotations.FieldBehavior]struct{}
	queryable  bool
}

// BuildResourcePlan builds and validates an immutable resource plan.
func BuildResourcePlan[R proto.Message](
	descriptor protoreflect.MessageDescriptor,
	opts ...PlanOption,
) (*ResourcePlan[R], error) {
	if descriptor == nil {
		return nil, fmt.Errorf("crud: resource descriptor is nil")
	}
	if err := validateResourceType[R](descriptor); err != nil {
		return nil, err
	}

	cfg := planConfig{
		defaultPageSize: defaultPageSize,
		maxPageSize:     defaultMaxPageSize,
		codec:           NewUnsignedPageTokenCodec(),
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("crud: plan option is nil")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}

	resource, ok := proto.GetExtension(descriptor.Options(), annotations.E_Resource).(*annotations.ResourceDescriptor)
	if !ok || resource == nil {
		return nil, fmt.Errorf("crud: %s has no google.api.resource annotation", descriptor.FullName())
	}
	if resource.GetType() == "" {
		return nil, fmt.Errorf("crud: %s resource type is empty", descriptor.FullName())
	}
	if len(resource.GetPattern()) == 0 {
		return nil, fmt.Errorf("crud: %s has no resource pattern", descriptor.FullName())
	}
	compiledPatterns, err := compileNamePatterns(resource.GetPattern()...)
	if err != nil {
		return nil, fmt.Errorf("crud: %s resource patterns: %w", descriptor.FullName(), err)
	}

	plan := &ResourcePlan[R]{
		descriptor:      descriptor,
		resourceType:    resource.GetType(),
		patterns:        slices.Clone(resource.GetPattern()),
		namePatterns:    compiledPatterns,
		fields:          make(map[string]FieldPlan),
		defaultPageSize: cfg.defaultPageSize,
		maxPageSize:     cfg.maxPageSize,
		codec:           cfg.codec,
	}

	var identifiers []protoreflect.FieldDescriptor
	scanFields(plan.fields, descriptor, "", map[protoreflect.FullName]bool{}, &identifiers)
	if len(identifiers) != 1 {
		return nil, fmt.Errorf("crud: %s must have exactly one IDENTIFIER field, got %d", descriptor.FullName(), len(identifiers))
	}
	identifier := identifiers[0]
	if identifier.Kind() != protoreflect.StringKind || identifier.IsList() || identifier.IsMap() {
		return nil, fmt.Errorf("crud: %s IDENTIFIER field must be a singular string", identifier.FullName())
	}
	plan.identifier = identifier

	plan.writablePaths = make([]string, 0, len(plan.fields))
	plan.queryablePaths = make([]string, 0, len(plan.fields))
	for path, field := range plan.fields {
		if plan.isWritablePath(path, field) {
			plan.writablePaths = append(plan.writablePaths, path)
		}
		if plan.isQueryablePath(path, field) {
			field.queryable = true
			plan.fields[path] = field
			plan.queryablePaths = append(plan.queryablePaths, path)
		}
	}
	sort.Strings(plan.writablePaths)
	sort.Strings(plan.queryablePaths)

	return plan, nil
}

// MustBuildResourcePlan builds an immutable resource plan or panics on an
// invalid descriptor, option, or generic resource type.
func MustBuildResourcePlan[R proto.Message](
	descriptor protoreflect.MessageDescriptor,
	opts ...PlanOption,
) *ResourcePlan[R] {
	plan, err := BuildResourcePlan[R](descriptor, opts...)
	if err != nil {
		panic(err)
	}
	return plan
}

// Descriptor returns the resource message descriptor.
func (p *ResourcePlan[R]) Descriptor() protoreflect.MessageDescriptor {
	return p.descriptor
}

// ResourceType returns the google.api.resource type.
func (p *ResourcePlan[R]) ResourceType() string {
	return p.resourceType
}

// Patterns returns a copy of the declared google.api.resource patterns.
func (p *ResourcePlan[R]) Patterns() []string {
	return slices.Clone(p.patterns)
}

// Identifier returns the unique IDENTIFIER field descriptor.
func (p *ResourcePlan[R]) Identifier() protoreflect.FieldDescriptor {
	return p.identifier
}

// Field returns the plan for a canonical protobuf snake_case field path.
func (p *ResourcePlan[R]) Field(path string) (FieldPlan, bool) {
	field, ok := p.fields[path]
	return field, ok
}

// WritablePaths returns mutable client-input paths in canonical sorted order.
func (p *ResourcePlan[R]) WritablePaths() []string {
	return slices.Clone(p.writablePaths)
}

// QueryablePaths returns non-identifier, non-input-only paths in canonical sorted order.
func (p *ResourcePlan[R]) QueryablePaths() []string {
	return slices.Clone(p.queryablePaths)
}

// Path returns the canonical protobuf snake_case path.
func (f FieldPlan) Path() string {
	return f.path
}

// Descriptor returns the leaf field descriptor.
func (f FieldPlan) Descriptor() protoreflect.FieldDescriptor {
	return f.descriptor
}

// HasBehavior reports whether the field declares the provided AIP behavior.
func (f FieldPlan) HasBehavior(behavior annotations.FieldBehavior) bool {
	_, ok := f.behaviors[behavior]
	return ok
}

// Queryable reports whether the field and its ancestors allow filtering/ordering.
func (f FieldPlan) Queryable() bool {
	return f.queryable
}

// PreparedCreate contains a filtered resource safe to pass beyond the service layer.
type PreparedCreate[R proto.Message] struct {
	resource R
}

// Resource returns the filtered create resource.
func (prepared PreparedCreate[R]) Resource() R { return prepared.resource }

// ImmutableComparison describes one direct or ancestor-selected immutable value comparison.
type ImmutableComparison struct {
	path   string
	direct bool
}

// Path returns the immutable resource field path.
func (comparison ImmutableComparison) Path() string { return comparison.path }

// Direct reports whether the immutable path itself was selected.
func (comparison ImmutableComparison) Direct() bool { return comparison.direct }

type immutableComparisonPlan struct {
	ImmutableComparison
	expectedPresent bool
}

type updateConfig struct {
	allowMissing bool
	etag         string
	etagOverride bool
}

// UpdateOption configures optional AIP update controls on PrepareUpdate.
type UpdateOption func(*updateConfig)

// WithAllowMissing enables or disables AIP-134 upsert intent on PreparedUpdate.
func WithAllowMissing(allow bool) UpdateOption {
	return func(cfg *updateConfig) {
		cfg.allowMissing = allow
	}
}

// WithExpectedEtag overrides the etag extracted from the request resource.
func WithExpectedEtag(etag string) UpdateOption {
	return func(cfg *updateConfig) {
		cfg.etag = etag
		cfg.etagOverride = true
	}
}

// PreparedUpdate contains filtered mutable values, a leaf WriteMask, immutable comparisons and update controls.
type PreparedUpdate[R proto.Message] struct {
	resource           R
	writeMask          *fieldmaskpb.FieldMask
	writeSet           map[string]struct{}
	clearedSubmessages map[string]struct{}
	comparisons        []immutableComparisonPlan
	expected           R
	etag               string
	allowMissing       bool
}

// Resource returns the filtered resource containing only mutable values selected by WriteMask.
func (prepared PreparedUpdate[R]) Resource() R { return prepared.resource }

// WriteMask returns the normalized mutable leaf mask.
func (prepared PreparedUpdate[R]) WriteMask() *fieldmaskpb.FieldMask {
	return prepared.writeMask
}

// Has reports whether the generated field path or any of its descendants is selected in WriteMask.
func (prepared PreparedUpdate[R]) Has(field FieldPath) bool {
	if field == nil {
		return false
	}
	target := field.String()
	if _, ok := prepared.writeSet[target]; ok {
		return true
	}
	if _, ok := prepared.clearedSubmessages[target]; ok {
		return true
	}
	prefix := target + "."
	for _, path := range prepared.writeMask.GetPaths() {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// IsCleared reports whether the selected field or an enclosing optional submessage is cleared by this update.
func (prepared PreparedUpdate[R]) IsCleared(field FieldPath) bool {
	if field == nil || !prepared.Has(field) {
		return false
	}
	target := field.String()
	if _, ok := prepared.clearedSubmessages[target]; ok {
		return true
	}
	for cleared := range prepared.clearedSubmessages {
		if strings.HasPrefix(target, cleared+".") {
			return true
		}
	}
	return !pathPresent(prepared.resource.ProtoReflect(), target, false)
}

// ApplyTo validates immutable intents against current, clones current, and merges WriteMask selections from Resource().
func (prepared PreparedUpdate[R]) ApplyTo(current R) (R, error) {
	var zero R
	if !protoMessageValid(current) {
		return zero, InternalError("resource", "current resource is nil")
	}
	if err := prepared.ValidateImmutable(current); err != nil {
		return zero, err
	}
	merged := cloneResource(current)
	dstRoot := merged.ProtoReflect()
	srcRoot := prepared.resource.ProtoReflect()

	if len(prepared.clearedSubmessages) > 0 {
		clearedPaths := make([]string, 0, len(prepared.clearedSubmessages))
		for path := range prepared.clearedSubmessages {
			clearedPaths = append(clearedPaths, path)
		}
		sort.Strings(clearedPaths)
		for _, path := range clearedPaths {
			clearPath(dstRoot, path)
		}
	}

	for _, leafPath := range prepared.writeMask.GetPaths() {
		if isUnderClearedSubmessage(leafPath, prepared.clearedSubmessages) {
			continue
		}
		applyLeafPath(dstRoot, srcRoot, leafPath)
	}
	return merged, nil
}

// Etag returns the expected concurrency control etag.
func (prepared PreparedUpdate[R]) Etag() string { return prepared.etag }

// AllowMissing reports whether AIP-134 allow_missing was enabled.
func (prepared PreparedUpdate[R]) AllowMissing() bool { return prepared.allowMissing }

// ImmutableComparisons returns immutable compare metadata without mutable value aliases.
func (prepared PreparedUpdate[R]) ImmutableComparisons() []ImmutableComparison {
	result := make([]ImmutableComparison, len(prepared.comparisons))
	for index, comparison := range prepared.comparisons {
		result[index] = comparison.ImmutableComparison
	}
	return result
}

// PrepareCreate validates REQUIRED input and removes IDENTIFIER/OUTPUT_ONLY fields.
func (p *ResourcePlan[R]) PrepareCreate(resource R) (PreparedCreate[R], error) {
	if !protoMessageValid(resource) {
		return PreparedCreate[R]{}, InvalidFieldValue("resource", "is nil")
	}
	if err := p.validateCreateRequired(resource.ProtoReflect(), p.descriptor, ""); err != nil {
		return PreparedCreate[R]{}, err
	}
	filtered := cloneResource(resource)
	p.clearCreateSystemFields(filtered.ProtoReflect(), p.descriptor, "")
	return PreparedCreate[R]{resource: filtered}, nil
}

// PrepareUpdate normalizes FieldMask, lifecycle partitions, etag extraction and immutable compare intents.
func (p *ResourcePlan[R]) PrepareUpdate(
	resource R,
	mask *fieldmaskpb.FieldMask,
	opts ...UpdateOption,
) (PreparedUpdate[R], error) {
	if !protoMessageValid(resource) {
		return PreparedUpdate[R]{}, InvalidFieldValue("resource", "is nil")
	}
	var cfg updateConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	normalizedPaths, wildcard, err := p.normalizeUpdateMask(resource, mask)
	if err != nil {
		return PreparedUpdate[R]{}, err
	}
	request := resource.ProtoReflect()
	if !cfg.etagOverride {
		if etagField, ok := p.fields["etag"]; ok &&
			etagField.descriptor.Kind() == protoreflect.StringKind &&
			!etagField.descriptor.IsList() && !etagField.descriptor.IsMap() {
			cfg.etag = request.Get(etagField.descriptor).String()
		}
	}

	writeSet := make(map[string]struct{})
	clearedSubmessages := make(map[string]struct{})
	comparisons := make([]immutableComparisonPlan, 0)
	if wildcard {
		fields := p.descriptor.Fields()
		for index := range fields.Len() {
			field := fields.Get(index)
			if err := p.collectUpdateSelection(
				request,
				string(field.Name()),
				field,
				false,
				false,
				writeSet,
				clearedSubmessages,
				&comparisons,
			); err != nil {
				return PreparedUpdate[R]{}, err
			}
		}
	} else {
		for _, path := range normalizedPaths {
			field := p.fields[path].descriptor
			if err := p.collectUpdateSelection(
				request,
				path,
				field,
				true,
				false,
				writeSet,
				clearedSubmessages,
				&comparisons,
			); err != nil {
				return PreparedUpdate[R]{}, err
			}
		}
	}

	writePaths := make([]string, 0, len(writeSet))
	for path := range writeSet {
		writePaths = append(writePaths, path)
	}
	sort.Strings(writePaths)
	sort.Slice(comparisons, func(left, right int) bool {
		return comparisons[left].path < comparisons[right].path
	})
	filtered := cloneResource(resource)
	p.filterUpdateResource(filtered.ProtoReflect(), writeSet, clearedSubmessages)
	var expected R
	if len(comparisons) > 0 {
		expected = cloneResource(resource)
	}
	return PreparedUpdate[R]{
		resource:           filtered,
		writeMask:          &fieldmaskpb.FieldMask{Paths: writePaths},
		writeSet:           writeSet,
		clearedSubmessages: clearedSubmessages,
		comparisons:        comparisons,
		expected:           expected,
		etag:               cfg.etag,
		allowMissing:       cfg.allowMissing,
	}, nil
}

// ValidateImmutable compares prepared immutable intentions against the current resource.
func (prepared PreparedUpdate[R]) ValidateImmutable(current R) error {
	if !protoMessageValid(current) {
		return InternalError("resource", "current immutable comparison resource is nil")
	}
	if len(prepared.comparisons) == 0 {
		return nil
	}
	expected := prepared.expected.ProtoReflect()
	actual := current.ProtoReflect()
	for _, comparison := range prepared.comparisons {
		field := fieldAtPath(expected.Descriptor(), comparison.path)
		if field == nil {
			return InternalError(comparison.path, "immutable field descriptor is missing")
		}
		actualPresent := pathPresent(actual, comparison.path, comparison.direct)
		if actualPresent != comparison.expectedPresent {
			return InvalidFieldValue(comparison.path, "immutable presence cannot change")
		}
		if !comparison.expectedPresent {
			continue
		}
		expectedValue, ok := valueAtPath(expected, comparison.path)
		if !ok {
			return InternalError(comparison.path, "expected immutable value is unavailable")
		}
		actualValue, ok := valueAtPath(actual, comparison.path)
		if !ok || !fieldValuesEqual(field, expectedValue, actualValue) {
			return InvalidFieldValue(comparison.path, "immutable value cannot change")
		}
	}
	return nil
}

// ToResponse validates canonical identity, clones the resource and removes INPUT_ONLY fields.
func (p *ResourcePlan[R]) ToResponse(resource R) (R, error) {
	if !protoMessageValid(resource) {
		var zero R
		return zero, InternalError("resource", "repository returned nil")
	}
	message := resource.ProtoReflect()
	name := message.Get(p.identifier).String()
	if err := matchNamePatterns(p.namePatterns, name); err != nil {
		var zero R
		return zero, InternalError("name", "repository returned invalid canonical resource name: %v", err)
	}
	response := cloneResource(resource)
	clearInputOnlyFields(response.ProtoReflect(), p.descriptor)
	return response, nil
}

// ToResponses applies ToResponse to every item and fails on nil or invalid entries.
func (p *ResourcePlan[R]) ToResponses(resources []R) ([]R, error) {
	responses := make([]R, len(resources))
	for index, resource := range resources {
		response, err := p.ToResponse(resource)
		if err != nil {
			return nil, InternalError("resources", "item %d: %v", index, err)
		}
		responses[index] = response
	}
	return responses, nil
}

func (p *ResourcePlan[R]) normalizeUpdateMask(resource R, mask *fieldmaskpb.FieldMask) ([]string, bool, error) {
	if mask == nil {
		message := resource.ProtoReflect()
		fields := p.descriptor.Fields()
		paths := make([]string, 0, fields.Len())
		for index := range fields.Len() {
			field := fields.Get(index)
			if !isImplicitlySelected(message, field) {
				continue
			}
			path := string(field.Name())
			if _, ok := p.fields[path]; ok {
				paths = append(paths, path)
			}
		}
		sort.Strings(paths)
		return paths, false, nil
	}
	if len(mask.GetPaths()) == 1 && mask.GetPaths()[0] == "*" {
		return nil, true, nil
	}
	seen := make(map[string]struct{}, len(mask.GetPaths()))
	for _, path := range mask.GetPaths() {
		if path == "*" {
			return nil, false, InvalidFieldMask("update_mask", "* must be the only path")
		}
		if err := validateMaskPathSyntax(path); err != nil {
			return nil, false, InvalidFieldMask("update_mask", "%v", err)
		}
		if _, ok := p.fields[path]; !ok {
			return nil, false, InvalidFieldMask("update_mask", "unknown or unsupported path %q", path)
		}
		seen[path] = struct{}{}
	}
	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for index := 1; index < len(paths); index++ {
		if strings.HasPrefix(paths[index], paths[index-1]+".") {
			return nil, false, InvalidFieldMask(
				"update_mask",
				"ancestor path %q overlaps descendant %q",
				paths[index-1],
				paths[index],
			)
		}
	}
	return paths, false, nil
}

func validateMaskPathSyntax(path string) error {
	if path == "" {
		return fmt.Errorf("path is empty")
	}
	if strings.TrimSpace(path) != path {
		return fmt.Errorf("path %q contains surrounding whitespace", path)
	}
	if strings.ContainsAny(path, "[]*") {
		return fmt.Errorf("path %q contains unsupported element traversal", path)
	}
	for segment := range strings.SplitSeq(path, ".") {
		if segment == "" {
			return fmt.Errorf("path %q contains an empty segment", path)
		}
	}
	return nil
}

func (p *ResourcePlan[R]) collectUpdateSelection(
	request protoreflect.Message,
	path string,
	field protoreflect.FieldDescriptor,
	direct bool,
	ancestorCleared bool,
	writeSet map[string]struct{},
	clearedSubmessages map[string]struct{},
	comparisons *[]immutableComparisonPlan,
) error {
	classification := p.classifyLifecycle(path)
	if classification.system {
		return nil
	}
	if classification.immutable {
		present := pathPresent(request, path, direct)
		if direct || present {
			*comparisons = append(*comparisons, immutableComparisonPlan{
				ImmutableComparison: ImmutableComparison{path: path, direct: direct},
				expectedPresent:     present,
			})
		}
		return nil
	}
	if !ancestorCleared && descriptorHasBehavior(field, annotations.FieldBehavior_REQUIRED) && !pathTruthy(request, path) {
		return InvalidFieldValue(path, "REQUIRED field must be present and truthy")
	}
	if shouldTraverse(field) {
		childAncestorCleared := ancestorCleared
		if !childAncestorCleared && !submessageHasValue(request, path) {
			childAncestorCleared = true
			clearedSubmessages[path] = struct{}{}
		}
		children := field.Message().Fields()
		for index := range children.Len() {
			child := children.Get(index)
			childPath := path + "." + string(child.Name())
			if err := p.collectUpdateSelection(
				request,
				childPath,
				child,
				false,
				childAncestorCleared,
				writeSet,
				clearedSubmessages,
				comparisons,
			); err != nil {
				return err
			}
		}
		return nil
	}
	writeSet[path] = struct{}{}
	return nil
}

type lifecycleClassification struct {
	system    bool
	immutable bool
}

func (p *ResourcePlan[R]) classifyLifecycle(path string) lifecycleClassification {
	if path == "etag" {
		return lifecycleClassification{system: true}
	}
	parts := strings.Split(path, ".")
	for index := range parts {
		prefix := strings.Join(parts[:index+1], ".")
		field, ok := p.fields[prefix]
		if !ok {
			continue
		}
		if field.HasBehavior(annotations.FieldBehavior_IDENTIFIER) || field.HasBehavior(annotations.FieldBehavior_OUTPUT_ONLY) {
			return lifecycleClassification{system: true}
		}
		if field.HasBehavior(annotations.FieldBehavior_IMMUTABLE) {
			return lifecycleClassification{immutable: true}
		}
	}
	return lifecycleClassification{}
}

func (p *ResourcePlan[R]) validateCreateRequired(
	message protoreflect.Message,
	descriptor protoreflect.MessageDescriptor,
	prefix string,
) error {
	fields := descriptor.Fields()
	for index := range fields.Len() {
		field := fields.Get(index)
		path := string(field.Name())
		if prefix != "" {
			path = prefix + "." + path
		}
		if p.classifyLifecycle(path).system {
			continue
		}
		if descriptorHasBehavior(field, annotations.FieldBehavior_REQUIRED) && !fieldTruthy(message, field) {
			return InvalidFieldValue(path, "REQUIRED field must be present and truthy")
		}
		if !shouldTraverse(field) || !message.Has(field) {
			continue
		}
		if err := p.validateCreateRequired(message.Get(field).Message(), field.Message(), path); err != nil {
			return err
		}
	}
	return nil
}

func (p *ResourcePlan[R]) clearCreateSystemFields(
	message protoreflect.Message,
	descriptor protoreflect.MessageDescriptor,
	prefix string,
) {
	fields := descriptor.Fields()
	for index := range fields.Len() {
		field := fields.Get(index)
		path := string(field.Name())
		if prefix != "" {
			path = prefix + "." + path
		}
		if p.classifyLifecycle(path).system {
			message.Clear(field)
			continue
		}
		if shouldTraverse(field) && message.Has(field) {
			p.clearCreateSystemFields(message.Mutable(field).Message(), field.Message(), path)
		}
	}
}

func (p *ResourcePlan[R]) filterUpdateResource(
	message protoreflect.Message,
	writeSet map[string]struct{},
	clearedSubmessages map[string]struct{},
) {
	for path := range clearedSubmessages {
		clearPath(message, path)
	}
	for path, field := range p.fields {
		classification := p.classifyLifecycle(path)
		if shouldTraverse(field.descriptor) && !classification.system && !classification.immutable {
			continue
		}
		if _, selected := writeSet[path]; selected {
			continue
		}
		clearPath(message, path)
	}
}

func clearInputOnlyFields(message protoreflect.Message, descriptor protoreflect.MessageDescriptor) {
	fields := descriptor.Fields()
	for index := range fields.Len() {
		field := fields.Get(index)
		if descriptorHasBehavior(field, annotations.FieldBehavior_INPUT_ONLY) {
			message.Clear(field)
			continue
		}
		if shouldTraverse(field) && message.Has(field) {
			clearInputOnlyFields(message.Mutable(field).Message(), field.Message())
		}
	}
}

func validateResourceType[R proto.Message](descriptor protoreflect.MessageDescriptor) error {
	typeOf := reflect.TypeFor[R]()
	if typeOf.Kind() != reflect.Pointer {
		return fmt.Errorf("crud: resource type %s must be a protobuf message pointer", typeOf)
	}
	message, ok := reflect.New(typeOf.Elem()).Interface().(proto.Message)
	if !ok {
		return fmt.Errorf("crud: resource type %s does not implement proto.Message", typeOf)
	}
	actual := message.ProtoReflect().Descriptor()
	if actual.FullName() != descriptor.FullName() {
		return fmt.Errorf("crud: resource type %s does not match descriptor %s", actual.FullName(), descriptor.FullName())
	}
	return nil
}

func scanFields(
	result map[string]FieldPlan,
	descriptor protoreflect.MessageDescriptor,
	prefix string,
	ancestors map[protoreflect.FullName]bool,
	identifiers *[]protoreflect.FieldDescriptor,
) {
	if ancestors[descriptor.FullName()] {
		return
	}
	nextAncestors := make(map[protoreflect.FullName]bool, len(ancestors)+1)
	for name := range ancestors {
		nextAncestors[name] = true
	}
	nextAncestors[descriptor.FullName()] = true

	fields := descriptor.Fields()
	for index := range fields.Len() {
		descriptorField := fields.Get(index)
		path := string(descriptorField.Name())
		if prefix != "" {
			path = prefix + "." + path
		}
		field := FieldPlan{
			path:       path,
			descriptor: descriptorField,
			behaviors:  fieldBehaviors(descriptorField),
		}
		result[path] = field
		if prefix == "" && field.HasBehavior(annotations.FieldBehavior_IDENTIFIER) {
			*identifiers = append(*identifiers, descriptorField)
		}
		if shouldTraverse(descriptorField) {
			scanFields(result, descriptorField.Message(), path, nextAncestors, identifiers)
		}
	}
}

func fieldBehaviors(field protoreflect.FieldDescriptor) map[annotations.FieldBehavior]struct{} {
	values, _ := proto.GetExtension(field.Options(), annotations.E_FieldBehavior).([]annotations.FieldBehavior)
	result := make(map[annotations.FieldBehavior]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func shouldTraverse(field protoreflect.FieldDescriptor) bool {
	if field.Kind() != protoreflect.MessageKind || field.IsList() || field.IsMap() {
		return false
	}
	return !strings.HasPrefix(string(field.Message().FullName()), "google.protobuf.")
}

func (p *ResourcePlan[R]) isWritablePath(path string, _ FieldPlan) bool {
	classification := p.classifyLifecycle(path)
	return !classification.system && !classification.immutable
}

func (p *ResourcePlan[R]) isQueryablePath(path string, field FieldPlan) bool {
	if field.HasBehavior(annotations.FieldBehavior_IDENTIFIER) {
		return false
	}
	parts := strings.Split(path, ".")
	for index := range parts {
		prefix := strings.Join(parts[:index+1], ".")
		ancestor, ok := p.fields[prefix]
		if !ok {
			continue
		}
		if ancestor.HasBehavior(annotations.FieldBehavior_IDENTIFIER) || ancestor.HasBehavior(annotations.FieldBehavior_INPUT_ONLY) {
			return false
		}
	}
	return true
}

func protoMessageValid(message proto.Message) bool {
	return message != nil && message.ProtoReflect().IsValid()
}

func cloneResource[R proto.Message](resource R) R {
	return proto.Clone(resource).(R)
}

func isImplicitlySelected(message protoreflect.Message, field protoreflect.FieldDescriptor) bool {
	if field.IsList() {
		return message.Get(field).List().Len() > 0
	}
	if field.IsMap() {
		return message.Get(field).Map().Len() > 0
	}
	if field.HasPresence() {
		return message.Has(field)
	}
	value := message.Get(field)
	switch field.Kind() {
	case protoreflect.BoolKind:
		return value.Bool()
	case protoreflect.EnumKind:
		return value.Enum() != field.Default().Enum()
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return value.Int() != 0
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return value.Uint() != 0
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return value.Float() != 0
	case protoreflect.StringKind:
		return value.String() != ""
	case protoreflect.BytesKind:
		return len(value.Bytes()) != 0
	default:
		return false
	}
}

func fieldAtPath(descriptor protoreflect.MessageDescriptor, path string) protoreflect.FieldDescriptor {
	parts := strings.Split(path, ".")
	for index, segment := range parts {
		field := descriptor.Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return nil
		}
		if index == len(parts)-1 {
			return field
		}
		if field.Kind() != protoreflect.MessageKind {
			return nil
		}
		descriptor = field.Message()
	}
	return nil
}

func valueAtPath(message protoreflect.Message, path string) (protoreflect.Value, bool) {
	parts := strings.Split(path, ".")
	for index, segment := range parts {
		field := message.Descriptor().Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return protoreflect.Value{}, false
		}
		if index == len(parts)-1 {
			return message.Get(field), true
		}
		if field.HasPresence() && !message.Has(field) {
			return protoreflect.Value{}, false
		}
		message = message.Get(field).Message()
	}
	return protoreflect.Value{}, false
}

func pathPresent(message protoreflect.Message, path string, direct bool) bool {
	parts := strings.Split(path, ".")
	for index, segment := range parts {
		field := message.Descriptor().Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return false
		}
		if index == len(parts)-1 {
			if field.IsList() {
				return message.Get(field).List().Len() > 0
			}
			if field.IsMap() {
				return message.Get(field).Map().Len() > 0
			}
			if field.HasPresence() {
				return message.Has(field)
			}
			return direct || isImplicitlySelected(message, field)
		}
		if field.HasPresence() && !message.Has(field) {
			return false
		}
		message = message.Get(field).Message()
	}
	return false
}

func pathTruthy(message protoreflect.Message, path string) bool {
	parts := strings.Split(path, ".")
	for index, segment := range parts {
		field := message.Descriptor().Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return false
		}
		if index == len(parts)-1 {
			return fieldTruthy(message, field)
		}
		if field.HasPresence() && !message.Has(field) {
			return false
		}
		message = message.Get(field).Message()
	}
	return false
}

func fieldTruthy(message protoreflect.Message, field protoreflect.FieldDescriptor) bool {
	if field.IsList() {
		return message.Get(field).List().Len() > 0
	}
	if field.IsMap() {
		return message.Get(field).Map().Len() > 0
	}
	if field.HasPresence() && !message.Has(field) {
		return false
	}
	value := message.Get(field)
	if field.Kind() == protoreflect.MessageKind || field.Kind() == protoreflect.GroupKind {
		nested := value.Message()
		fields := field.Message().Fields()
		for index := range fields.Len() {
			if fieldTruthy(nested, fields.Get(index)) {
				return true
			}
		}
		return false
	}
	return isImplicitlySelected(message, field)
}

func clearPath(message protoreflect.Message, path string) {
	parts := strings.Split(path, ".")
	for index, segment := range parts {
		field := message.Descriptor().Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return
		}
		if index == len(parts)-1 {
			message.Clear(field)
			return
		}
		if field.HasPresence() && !message.Has(field) {
			return
		}
		message = message.Mutable(field).Message()
	}
}

func submessageHasValue(message protoreflect.Message, path string) bool {
	parts := strings.Split(path, ".")
	for _, segment := range parts {
		field := message.Descriptor().Fields().ByName(protoreflect.Name(segment))
		if field == nil || !message.Has(field) {
			return false
		}
		message = message.Get(field).Message()
	}
	return true
}

func isUnderClearedSubmessage(leafPath string, cleared map[string]struct{}) bool {
	for prefix := range cleared {
		if strings.HasPrefix(leafPath, prefix+".") {
			return true
		}
	}
	return false
}

func applyLeafPath(dstRoot, srcRoot protoreflect.Message, leafPath string) {
	parts := strings.Split(leafPath, ".")
	src := srcRoot
	srcPresent := true
	hasRealOneofAncestor := false
	var leafField protoreflect.FieldDescriptor
	for index, segment := range parts {
		field := src.Descriptor().Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return
		}
		if index == len(parts)-1 {
			leafField = field
			break
		}
		if !src.Has(field) {
			srcPresent = false
			break
		}
		if oneof := field.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
			hasRealOneofAncestor = true
		}
		src = src.Get(field).Message()
	}

	if leafField == nil {
		leafField = fieldAtPath(dstRoot.Descriptor(), leafPath)
		if leafField == nil {
			return
		}
	}

	hasValue := srcPresent && leafHasCopyableValue(src, leafField)
	if !hasValue {
		if srcPresent && hasRealOneofAncestor {
			dst := dstRoot
			for index := range len(parts) - 1 {
				field := dst.Descriptor().Fields().ByName(protoreflect.Name(parts[index]))
				if field == nil {
					return
				}
				dst = dst.Mutable(field).Message()
			}
			dst.Clear(leafField)
			return
		}
		clearPath(dstRoot, leafPath)
		return
	}

	dst := dstRoot
	for index := range len(parts) - 1 {
		field := dst.Descriptor().Fields().ByName(protoreflect.Name(parts[index]))
		if field == nil {
			return
		}
		dst = dst.Mutable(field).Message()
	}

	switch {
	case leafField.IsList():
		dst.Clear(leafField)
		srcList := src.Get(leafField).List()
		dstList := dst.Mutable(leafField).List()
		for idx := range srcList.Len() {
			dstList.Append(cloneSingularFieldValue(leafField, srcList.Get(idx)))
		}
	case leafField.IsMap():
		dst.Clear(leafField)
		srcMap := src.Get(leafField).Map()
		dstMap := dst.Mutable(leafField).Map()
		srcMap.Range(func(key protoreflect.MapKey, val protoreflect.Value) bool {
			dstMap.Set(key, cloneSingularFieldValue(leafField.MapValue(), val))
			return true
		})
	default:
		dst.Set(leafField, cloneSingularFieldValue(leafField, src.Get(leafField)))
	}
}

func leafHasCopyableValue(message protoreflect.Message, field protoreflect.FieldDescriptor) bool {
	if field.IsList() {
		return message.Get(field).List().Len() > 0
	}
	if field.IsMap() {
		return message.Get(field).Map().Len() > 0
	}
	if field.HasPresence() {
		return message.Has(field)
	}
	return isImplicitlySelected(message, field)
}

func cloneSingularFieldValue(field protoreflect.FieldDescriptor, val protoreflect.Value) protoreflect.Value {
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return protoreflect.ValueOfMessage(proto.Clone(val.Message().Interface()).ProtoReflect())
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes(slices.Clone(val.Bytes()))
	default:
		return val
	}
}

func descriptorHasBehavior(field protoreflect.FieldDescriptor, behavior annotations.FieldBehavior) bool {
	values, _ := proto.GetExtension(field.Options(), annotations.E_FieldBehavior).([]annotations.FieldBehavior)
	return slices.Contains(values, behavior)
}

func fieldValuesEqual(
	field protoreflect.FieldDescriptor,
	left protoreflect.Value,
	right protoreflect.Value,
) bool {
	if field.IsList() {
		leftList, rightList := left.List(), right.List()
		if leftList.Len() != rightList.Len() {
			return false
		}
		for index := range leftList.Len() {
			if !singularFieldValuesEqual(field, leftList.Get(index), rightList.Get(index)) {
				return false
			}
		}
		return true
	}
	if field.IsMap() {
		leftMap, rightMap := left.Map(), right.Map()
		if leftMap.Len() != rightMap.Len() {
			return false
		}
		equal := true
		leftMap.Range(func(key protoreflect.MapKey, leftValue protoreflect.Value) bool {
			if !rightMap.Has(key) || !singularFieldValuesEqual(field.MapValue(), leftValue, rightMap.Get(key)) {
				equal = false
				return false
			}
			return true
		})
		return equal
	}
	return singularFieldValuesEqual(field, left, right)
}

func singularFieldValuesEqual(
	field protoreflect.FieldDescriptor,
	left protoreflect.Value,
	right protoreflect.Value,
) bool {
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return proto.Equal(left.Message().Interface(), right.Message().Interface())
	case protoreflect.BytesKind:
		return bytes.Equal(left.Bytes(), right.Bytes())
	default:
		return left.Interface() == right.Interface()
	}
}

type compiledNamePattern struct {
	raw      string
	skeleton string
}

func compileNamePatterns(patterns ...string) ([]compiledNamePattern, error) {
	seenRaw := make(map[string]struct{}, len(patterns))
	skeletons := make(map[string]string, len(patterns))
	compiled := make([]compiledNamePattern, 0, len(patterns))
	for _, raw := range patterns {
		if _, duplicate := seenRaw[raw]; duplicate {
			return nil, fmt.Errorf("duplicate resource name pattern %q", raw)
		}
		pattern, err := compileSingleNamePattern(raw)
		if err != nil {
			return nil, err
		}
		if previous, duplicate := skeletons[pattern.skeleton]; duplicate {
			return nil, fmt.Errorf("resource name patterns %q and %q have the same skeleton", previous, raw)
		}
		seenRaw[raw] = struct{}{}
		skeletons[pattern.skeleton] = raw
		compiled = append(compiled, pattern)
	}
	return compiled, nil
}

func compileSingleNamePattern(raw string) (compiledNamePattern, error) {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return compiledNamePattern{}, fmt.Errorf("resource name pattern %q must be a non-empty relative path", raw)
	}
	if err := resourcename.ValidatePattern(raw); err != nil {
		return compiledNamePattern{}, fmt.Errorf("resource name pattern %q: %w", raw, err)
	}
	variables := make(map[string]struct{})
	var skeleton []string
	var sc resourcename.Scanner
	sc.Init(raw)
	for index := 0; sc.Scan(); index++ {
		seg := sc.Segment()
		wantVariable := index%2 == 1
		if seg.IsVariable() != wantVariable {
			return compiledNamePattern{}, fmt.Errorf("resource name pattern %q has invalid segment order at %q", raw, seg)
		}
		if seg.IsVariable() {
			variable := string(seg.Literal())
			if _, duplicate := variables[variable]; duplicate {
				return compiledNamePattern{}, fmt.Errorf("resource name pattern %q repeats variable %q", raw, variable)
			}
			variables[variable] = struct{}{}
			skeleton = append(skeleton, "{}")
		} else {
			skeleton = append(skeleton, string(seg.Literal()))
		}
	}
	return compiledNamePattern{
		raw:      raw,
		skeleton: strings.Join(skeleton, "/"),
	}, nil
}

func matchNamePatterns(patterns []compiledNamePattern, value string) error {
	if value == "" || strings.HasPrefix(value, "/") || strings.HasSuffix(value, "/") {
		return fmt.Errorf("resource name %q must be a non-empty relative path", value)
	}
	matched := ""
	for _, pattern := range patterns {
		if !resourcename.Match(pattern.raw, value) {
			continue
		}
		if matched != "" {
			return fmt.Errorf("resource name %q matches multiple patterns %q and %q", value, matched, pattern.raw)
		}
		matched = pattern.raw
	}
	if matched == "" {
		return fmt.Errorf("resource name %q does not match a declared pattern", value)
	}
	return nil
}
