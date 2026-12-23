// Package mapper 提供 ORM 无关的持久化对象到 Protobuf 资源单向读投影，
// 在构造期静态校验同名字段、子消息拍平、显式映射、类型转换器与资源名格式化器。
package mapper

import (
	"fmt"
	"go/token"
	"reflect"
	"slices"
	"strings"

	corecrud "github.com/Servora-Kit/servora/crud"
	"github.com/jinzhu/copier"
	annotations "google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// FieldPath is implemented by generated typed resource field identities.
type FieldPath = corecrud.FieldPath

// Option configures a ResourceMapper before immutable construction.
type Option interface {
	apply(*mapperOptions) error
}

type optionFunc func(*mapperOptions) error

func (option optionFunc) apply(options *mapperOptions) error { return option(options) }

// WithOptions bundles multiple mapper options into one reusable Option.
func WithOptions(opts ...Option) Option {
	cloned := slices.Clone(opts)
	return optionFunc(func(options *mapperOptions) error {
		for index, opt := range cloned {
			if opt == nil {
				return fmt.Errorf("mapper: bundled option %d is nil", index)
			}
			if err := opt.apply(options); err != nil {
				return err
			}
		}
		return nil
	})
}

type fieldMappingOption struct {
	poField string
	field   FieldPath
}

type hookOption struct {
	poType  reflect.Type
	dtoType reflect.Type
	invoke  func(any, proto.Message) error
}

type resourceNameOption struct {
	poType reflect.Type
	invoke func(any) (string, error)
}

type mapperOptions struct {
	converters     []copier.TypeConverter
	mappings       []fieldMappingOption
	flattens       []FieldPath
	structPrefixes []string
	hooks          []hookOption
	resourceName   *resourceNameOption
}

// WithConverters appends explicit converters after the framework defaults.
func WithConverters(converters ...TypeConverter) Option {
	cloned := slices.Clone(converters)
	return optionFunc(func(options *mapperOptions) error {
		for index, converter := range cloned {
			if converter.Fn == nil || converter.SrcType == nil || converter.DstType == nil {
				return fmt.Errorf("mapper: converter %d is incomplete", index)
			}
		}
		options.converters = append(options.converters, cloned...)
		return nil
	})
}

// WithFieldMapping maps one PO Go field (top-level or dotted nested path such as "Spec.DisplayName")
// to one generated top-level or nested singular-message resource field.
func WithFieldMapping(poField string, resourceField FieldPath) Option {
	return optionFunc(func(options *mapperOptions) error {
		if strings.TrimSpace(poField) == "" {
			return fmt.Errorf("mapper: PO field name is empty")
		}
		if isNilFieldPath(resourceField) {
			return fmt.Errorf("mapper: resource field path is nil")
		}
		options.mappings = append(options.mappings, fieldMappingOption{poField: poField, field: resourceField})
		return nil
	})
}

// WithStructPrefix registers nested struct fields on PO (e.g. "Spec", "Status") whose exported fields
// automatically project into unmapped top-level DTO fields (including nested submessages and repeated message slices).
func WithStructPrefix(prefixes ...string) Option {
	cloned := slices.Clone(prefixes)
	return optionFunc(func(options *mapperOptions) error {
		if len(cloned) == 0 {
			return fmt.Errorf("mapper: WithStructPrefix requires at least one struct path")
		}
		for index, prefix := range cloned {
			if strings.TrimSpace(prefix) == "" {
				return fmt.Errorf("mapper: WithStructPrefix path %d is empty", index)
			}
		}
		options.structPrefixes = append(options.structPrefixes, cloned...)
		return nil
	})
}

// WithFlatten automatically projects exported same-name PO fields into the direct
// leaf fields of each specified singular nested message (e.g. Profile or Profile.Address).
// Explicit WithFieldMapping entries take precedence over flattened same-name matching.
func WithFlatten(subMessages ...FieldPath) Option {
	cloned := slices.Clone(subMessages)
	return optionFunc(func(options *mapperOptions) error {
		if len(cloned) == 0 {
			return fmt.Errorf("mapper: WithFlatten requires at least one sub-message field")
		}
		for index, sub := range cloned {
			if isNilFieldPath(sub) {
				return fmt.Errorf("mapper: WithFlatten field path %d is nil", index)
			}
		}
		options.flattens = append(options.flattens, cloned...)
		return nil
	})
}

// WithPostToDTOHook adds a typed deterministic local post-projection hook.
func WithPostToDTOHook[DTO proto.Message, PO any](hook func(*PO, DTO) error) Option {
	return optionFunc(func(options *mapperOptions) error {
		if hook == nil {
			return fmt.Errorf("mapper: post hook is nil")
		}
		options.hooks = append(options.hooks, hookOption{
			poType:  reflect.TypeFor[PO](),
			dtoType: reflect.TypeFor[DTO](),
			invoke: func(po any, dto proto.Message) error {
				return hook(po.(*PO), dto.(DTO))
			},
		})
		return nil
	})
}

// WithResourceName configures the canonical resource-name formatter.
func WithResourceName[PO any](formatter func(*PO) (string, error)) Option {
	return optionFunc(func(options *mapperOptions) error {
		if formatter == nil {
			return fmt.Errorf("mapper: resource name formatter is nil")
		}
		if options.resourceName != nil {
			return fmt.Errorf("mapper: resource name formatter is configured more than once")
		}
		options.resourceName = &resourceNameOption{
			poType: reflect.TypeFor[PO](),
			invoke: func(po any) (string, error) {
				return formatter(po.(*PO))
			},
		}
		return nil
	})
}

type nestedStep struct {
	fieldIndex []int
	elemType   reflect.Type
}

type sourcePathStep struct {
	fieldIndex []int
}

type sourceFieldPath struct {
	raw        string
	topLevel   string
	steps      []sourcePathStep
	leafType   reflect.Type
	isDotted   bool
}

type nestedFieldProjection struct {
	sourceSteps []sourcePathStep
	steps       []nestedStep
	leafIndex   []int
	compute     func(reflect.Value) (reflect.Value, bool, error)
}

// ResourceMapper projects storage POs to generated CRUD resource messages.
type ResourceMapper[DTO proto.Message, PO any] struct {
	dtoType      reflect.Type
	poType       reflect.Type
	copyOption   copier.Option
	nested       []nestedFieldProjection
	hooks        []hookOption
	resourceName *resourceNameOption
	identifier   protoreflect.FieldDescriptor
}

// NewResourceMapper validates configuration and returns an immutable read mapper.
func NewResourceMapper[DTO proto.Message, PO any](options ...Option) (*ResourceMapper[DTO, PO], error) {
	dtoType := reflect.TypeFor[DTO]()
	if dtoType.Kind() != reflect.Pointer || !dtoType.Implements(reflect.TypeFor[proto.Message]()) {
		return nil, fmt.Errorf("mapper: DTO %v must be a protobuf message pointer", dtoType)
	}
	poType := reflect.TypeFor[PO]()
	if poType.Kind() != reflect.Struct {
		return nil, fmt.Errorf("mapper: PO %v must be a non-pointer struct", poType)
	}
	configuration := mapperOptions{converters: builtinConverters()}
	for index, option := range options {
		if option == nil {
			return nil, fmt.Errorf("mapper: option %d is nil", index)
		}
		if err := option.apply(&configuration); err != nil {
			return nil, err
		}
	}
	converters, err := validateAndWrapConverters(configuration.converters)
	if err != nil {
		return nil, err
	}
	configuration.converters = converters
	dto := reflect.New(dtoType.Elem()).Interface().(DTO)
	descriptor := dto.ProtoReflect().Descriptor()
	if configuration.resourceName != nil && configuration.resourceName.poType != poType {
		return nil, fmt.Errorf("mapper: resource name formatter PO type %v, want %v", configuration.resourceName.poType, poType)
	}
	identifier, err := resourceIdentifier(descriptor)
	if err != nil {
		return nil, err
	}
	copyOption := copier.Option{
		IgnoreEmpty:   false,
		CaseSensitive: true,
		DeepCopy:      true,
		Converters:    slices.Clone(configuration.converters),
	}
	fieldNameMap := make(map[string]string, len(configuration.mappings))
	explicitSources := make(map[string]struct{}, len(configuration.mappings))
	seenSources := make(map[string]struct{}, len(configuration.mappings))
	seenTargets := make(map[protoreflect.FullName]struct{}, len(configuration.mappings))
	seenTargetPaths := make(map[string]struct{}, len(configuration.mappings))
	nestedTopLevelTargets := make(map[protoreflect.FullName]struct{})
	var nested []nestedFieldProjection
	for _, mapping := range configuration.mappings {
		sourcePath, err := resolveSourceFieldPath(poType, mapping.poField)
		if err != nil {
			return nil, err
		}
		if _, duplicate := seenSources[sourcePath.raw]; duplicate {
			return nil, fmt.Errorf("mapper: PO field %q is mapped more than once", mapping.poField)
		}
		target := mapping.field.Descriptor()
		rawPath := mapping.field.String()
		if target == nil || strings.TrimSpace(rawPath) == "" {
			return nil, fmt.Errorf("mapper: resource field %q has invalid descriptor", rawPath)
		}
		parts := strings.Split(rawPath, ".")
		if slices.Contains(parts, "") {
			return nil, fmt.Errorf("mapper: resource field path %q has an empty segment", rawPath)
		}
		for existingPath := range seenTargetPaths {
			if existingPath == rawPath {
				return nil, fmt.Errorf("mapper: resource field %s is mapped more than once", target.FullName())
			}
			if strings.HasPrefix(rawPath, existingPath+".") || strings.HasPrefix(existingPath, rawPath+".") {
				return nil, fmt.Errorf("mapper: resource field %q overlaps with mapped path %q", rawPath, existingPath)
			}
		}
		if _, duplicate := seenTargets[target.FullName()]; duplicate {
			return nil, fmt.Errorf("mapper: resource field %s is mapped more than once", target.FullName())
		}
		if len(parts) == 1 && !sourcePath.isDotted && !needsStructuralProjection(sourcePath.leafType, dtoFieldType(dtoType.Elem(), target.Name()), configuration.converters) {
			if target.ContainingMessage().FullName() != descriptor.FullName() {
				return nil, fmt.Errorf("mapper: resource field %q is not a top-level field of %s", rawPath, descriptor.FullName())
			}
			if rawPath != string(target.Name()) {
				return nil, fmt.Errorf("mapper: resource field path %q does not match descriptor %s", rawPath, target.Name())
			}
			destination, ok := protoGoField(dtoType.Elem(), target.Name())
			if !ok {
				return nil, fmt.Errorf("mapper: generated DTO Go field for %s is missing", target.FullName())
			}
			if !typesMappable(sourcePath.leafType, destination.Type, configuration.converters) {
				return nil, fmt.Errorf("mapper: no converter from %v to %v for %s", sourcePath.leafType, destination.Type, target.FullName())
			}
			fieldNameMap[sourcePath.topLevel] = destination.Name
		} else {
			projection, rootField, err := compileNestedProjection(
				descriptor,
				dtoType.Elem(),
				sourcePath,
				rawPath,
				parts,
				target,
				configuration.converters,
			)
			if err != nil {
				return nil, err
			}
			nested = append(nested, projection)
			if len(parts) > 1 {
				nestedTopLevelTargets[rootField.FullName()] = struct{}{}
			}
			if !sourcePath.isDotted {
				fieldNameMap[sourcePath.topLevel] = ""
			}
		}
		explicitSources[sourcePath.raw] = struct{}{}
		seenSources[sourcePath.raw] = struct{}{}
		seenTargets[target.FullName()] = struct{}{}
		seenTargetPaths[rawPath] = struct{}{}
	}
	if len(configuration.flattens) > 0 {
		if err := expandFlattenedProjections(
			descriptor,
			dtoType.Elem(),
			poType,
			identifier,
			configuration.resourceName != nil,
			configuration.flattens,
			configuration.converters,
			explicitSources,
			seenSources,
			seenTargets,
			seenTargetPaths,
			nestedTopLevelTargets,
			fieldNameMap,
			&nested,
		); err != nil {
			return nil, err
		}
	}

	resolvedPrefixes := make([]sourceFieldPath, 0, len(configuration.structPrefixes))
	seenPrefixes := make(map[string]struct{}, len(configuration.structPrefixes))
	for _, prefix := range configuration.structPrefixes {
		sp, err := resolveSourceFieldPath(poType, prefix)
		if err != nil {
			return nil, fmt.Errorf("mapper: struct prefix %q: %w", prefix, err)
		}
		elemType := sp.leafType
		if elemType.Kind() == reflect.Pointer {
			elemType = elemType.Elem()
		}
		if elemType.Kind() != reflect.Struct {
			return nil, fmt.Errorf("mapper: struct prefix %q resolves to non-struct type %v", prefix, sp.leafType)
		}
		if _, dup := seenPrefixes[sp.raw]; dup {
			return nil, fmt.Errorf("mapper: struct prefix %q is registered more than once", sp.raw)
		}
		seenPrefixes[sp.raw] = struct{}{}
		resolvedPrefixes = append(resolvedPrefixes, sp)
		// Prevent copier from attempting shallow same-name copy of the prefix struct itself.
		if !sp.isDotted {
			if _, exists := fieldNameMap[sp.topLevel]; !exists {
				fieldNameMap[sp.topLevel] = ""
			}
		}
	}

	fields := descriptor.Fields()
	for index := range fields.Len() {
		target := fields.Get(index)
		if _, explicitlyMapped := seenTargets[target.FullName()]; explicitlyMapped {
			continue
		}
		destination, ok := protoGoField(dtoType.Elem(), target.Name())
		if !ok {
			return nil, fmt.Errorf("mapper: generated DTO Go field for %s is missing", target.FullName())
		}

		var candidates []sourceFieldPath
		if source, ok := matchExportedField(poType, destination.Name); ok {
			if _, explicitlyMapped := seenSources[source.Name]; !explicitlyMapped {
				candidates = append(candidates, sourceFieldPath{
					raw:      source.Name,
					topLevel: source.Name,
					steps:    []sourcePathStep{{fieldIndex: slices.Clone(source.Index)}},
					leafType: source.Type,
				})
			}
		}
		for _, pref := range resolvedPrefixes {
			if target.FullName() == identifier.FullName() && configuration.resourceName != nil {
				continue
			}
			prefStruct := pref.leafType
			if prefStruct.Kind() == reflect.Pointer {
				prefStruct = prefStruct.Elem()
			}
			source, ok := matchExportedField(prefStruct, destination.Name)
			if !ok {
				continue
			}
			fullRaw := pref.raw + "." + source.Name
			if _, explicitlyMapped := seenSources[fullRaw]; explicitlyMapped {
				continue
			}
			steps := append(slices.Clone(pref.steps), sourcePathStep{fieldIndex: slices.Clone(source.Index)})
			candidates = append(candidates, sourceFieldPath{
				raw:      fullRaw,
				topLevel: pref.topLevel,
				steps:    steps,
				leafType: source.Type,
				isDotted: true,
			})
		}

		if len(candidates) == 0 {
			continue
		}
		if len(candidates) > 1 {
			names := make([]string, len(candidates))
			for i, c := range candidates {
				names[i] = c.raw
			}
			return nil, fmt.Errorf("mapper: DTO field %s ambiguously matches multiple source fields %v", target.FullName(), names)
		}

		chosen := candidates[0]
		if _, hasNestedChildren := nestedTopLevelTargets[target.FullName()]; hasNestedChildren {
			return nil, fmt.Errorf("mapper: same-name PO field %q conflicts with nested mapping under %s", chosen.raw, target.FullName())
		}
		if !chosen.isDotted && !needsStructuralProjection(chosen.leafType, destination.Type, configuration.converters) {
			if !typesMappable(chosen.leafType, destination.Type, configuration.converters) {
				return nil, fmt.Errorf("mapper: no converter from %v to %v for same-name field %s", chosen.leafType, destination.Type, target.FullName())
			}
			if chosen.topLevel != destination.Name {
				fieldNameMap[chosen.topLevel] = destination.Name
			}
		} else {
			compute, ok, err := compileValueProjector(chosen.leafType, destination.Type, configuration.converters)
			if err != nil {
				return nil, fmt.Errorf("mapper: field %s from %q: %w", target.FullName(), chosen.raw, err)
			}
			if !ok {
				return nil, fmt.Errorf("mapper: no converter from %v to %v for same-name field %s", chosen.leafType, destination.Type, target.FullName())
			}
			nested = append(nested, nestedFieldProjection{
				sourceSteps: chosen.steps,
				leafIndex:   slices.Clone(destination.Index),
				compute:     compute,
			})
			if !chosen.isDotted {
				fieldNameMap[chosen.topLevel] = ""
			}
		}
		seenSources[chosen.raw] = struct{}{}
	}
	if len(fieldNameMap) > 0 {
		copyOption.FieldNameMapping = []copier.FieldNameMapping{{
			SrcType: reflect.New(poType).Elem().Interface(),
			DstType: reflect.New(dtoType.Elem()).Elem().Interface(),
			Mapping: fieldNameMap,
		}}
	}
	for index, hook := range configuration.hooks {
		if hook.poType != poType || hook.dtoType != dtoType {
			return nil, fmt.Errorf("mapper: post hook %d has types (%v, %v), want (%v, %v)", index, hook.dtoType, hook.poType, dtoType, poType)
		}
	}
	return &ResourceMapper[DTO, PO]{
		dtoType:      dtoType,
		poType:       poType,
		copyOption:   copyOption,
		nested:       nested,
		hooks:        slices.Clone(configuration.hooks),
		resourceName: configuration.resourceName,
		identifier:   identifier,
	}, nil
}

// TryToDTO converts one PO and returns mapping errors for callers that intentionally handle them. Nil input returns (nil, nil).
func (mapper *ResourceMapper[DTO, PO]) TryToDTO(po *PO) (DTO, error) {
	var zero DTO
	if po == nil {
		return zero, nil
	}
	dtoValue := reflect.New(mapper.dtoType.Elem())
	dto := dtoValue.Interface().(DTO)
	if err := copyWithRecovery(dto, po, mapper.copyOption); err != nil {
		return zero, fmt.Errorf("mapper: copy PO to DTO: %w", err)
	}
	if len(mapper.nested) > 0 {
		if err := applyNestedProjections(dtoValue.Elem(), reflect.ValueOf(po).Elem(), mapper.nested); err != nil {
			return zero, fmt.Errorf("mapper: copy PO to DTO: %w", err)
		}
	}
	for index, hook := range mapper.hooks {
		if err := hook.invoke(po, dto); err != nil {
			return zero, fmt.Errorf("mapper: post hook %d: %w", index, err)
		}
	}
	if mapper.resourceName != nil {
		name, err := mapper.resourceName.invoke(po)
		if err != nil {
			return zero, fmt.Errorf("mapper: format resource name: %w", err)
		}
		dto.ProtoReflect().Set(mapper.identifier, protoreflect.ValueOfString(name))
	}
	clonedMessage := proto.Clone(dto)
	cloned, ok := clonedMessage.(DTO)
	if !ok {
		return zero, fmt.Errorf("mapper: cloned DTO has unexpected type %T", clonedMessage)
	}
	return cloned, nil
}

// ToDTO converts one PO and panics when TryToDTO returns an error.
func (mapper *ResourceMapper[DTO, PO]) ToDTO(po *PO) DTO {
	dto, err := mapper.TryToDTO(po)
	if err != nil {
		panic("mapper: ToDTO: " + err.Error())
	}
	return dto
}

// TryToDTOs converts a batch, preserving strict 1:1 order and returning mapping errors or nil-entry errors to the caller.
func (mapper *ResourceMapper[DTO, PO]) TryToDTOs(pos []*PO) ([]DTO, error) {
	if len(pos) == 0 {
		return nil, nil
	}
	result := make([]DTO, len(pos))
	for index, po := range pos {
		if po == nil {
			return nil, fmt.Errorf("mapper: PO at index %d is nil", index)
		}
		dto, err := mapper.TryToDTO(po)
		if err != nil {
			return nil, fmt.Errorf("mapper: PO at index %d: %w", index, err)
		}
		result[index] = dto
	}
	return result, nil
}

// ToDTOs converts a batch and panics when TryToDTOs returns an error.
func (mapper *ResourceMapper[DTO, PO]) ToDTOs(pos []*PO) []DTO {
	dtos, err := mapper.TryToDTOs(pos)
	if err != nil {
		panic("mapper: ToDTOs: " + err.Error())
	}
	return dtos
}

func resourceIdentifier(descriptor protoreflect.MessageDescriptor) (protoreflect.FieldDescriptor, error) {
	var identifier protoreflect.FieldDescriptor
	fields := descriptor.Fields()
	for index := 0; index < fields.Len(); index++ {
		field := fields.Get(index)
		behaviors, _ := proto.GetExtension(field.Options(), annotations.E_FieldBehavior).([]annotations.FieldBehavior)
		for _, behavior := range behaviors {
			if behavior != annotations.FieldBehavior_IDENTIFIER {
				continue
			}
			if identifier != nil {
				return nil, fmt.Errorf("mapper: %s has multiple IDENTIFIER fields", descriptor.FullName())
			}
			identifier = field
		}
	}
	if identifier == nil || identifier.Kind() != protoreflect.StringKind || identifier.IsList() {
		return nil, fmt.Errorf("mapper: %s must have one singular string IDENTIFIER field", descriptor.FullName())
	}
	return identifier, nil
}

func matchExportedField(structType reflect.Type, targetName string) (reflect.StructField, bool) {
	if field, ok := structType.FieldByName(targetName); ok && field.PkgPath == "" {
		return field, true
	}
	field, ok := structType.FieldByNameFunc(func(name string) bool {
		return token.IsExported(name) && strings.EqualFold(name, targetName)
	})
	if !ok || field.PkgPath != "" {
		return reflect.StructField{}, false
	}
	return field, true
}

func protoGoField(dtoType reflect.Type, name protoreflect.Name) (reflect.StructField, bool) {
	for field := range dtoType.Fields() {
		for part := range strings.SplitSeq(field.Tag.Get("protobuf"), ",") {
			if strings.TrimPrefix(part, "name=") == string(name) && strings.HasPrefix(part, "name=") {
				return field, true
			}
		}
	}
	return reflect.StructField{}, false
}

func typesMappable(source, destination reflect.Type, converters []copier.TypeConverter) bool {
	if source.AssignableTo(destination) {
		return true
	}
	for _, converter := range converters {
		if reflect.TypeOf(converter.SrcType) == source && reflect.TypeOf(converter.DstType) == destination {
			return true
		}
	}
	return false
}

func expandFlattenedProjections(
	rootDescriptor protoreflect.MessageDescriptor,
	rootGoType reflect.Type,
	poType reflect.Type,
	identifier protoreflect.FieldDescriptor,
	hasResourceNameFormatter bool,
	flattens []FieldPath,
	converters []copier.TypeConverter,
	explicitSources map[string]struct{},
	seenSources map[string]struct{},
	seenTargets map[protoreflect.FullName]struct{},
	seenTargetPaths map[string]struct{},
	nestedTopLevelTargets map[protoreflect.FullName]struct{},
	fieldNameMap map[string]string,
	nested *[]nestedFieldProjection,
) error {
	topLevelByGoName := make(map[string]protoreflect.FieldDescriptor)
	topFields := rootDescriptor.Fields()
	for index := range topFields.Len() {
		topField := topFields.Get(index)
		if _, mapped := seenTargets[topField.FullName()]; mapped {
			continue
		}
		if goTopField, ok := protoGoField(rootGoType, topField.Name()); ok {
			topLevelByGoName[strings.ToLower(goTopField.Name)] = topField
		}
	}

	seenFlattens := make(map[protoreflect.FullName]struct{}, len(flattens))
	flattenedSources := make(map[string]protoreflect.FullName)

	for _, subMsgPath := range flattens {
		subTarget := subMsgPath.Descriptor()
		prefixPath := subMsgPath.String()
		if subTarget == nil || strings.TrimSpace(prefixPath) == "" {
			return fmt.Errorf("mapper: flattened field %q has invalid descriptor", prefixPath)
		}
		parts := strings.Split(prefixPath, ".")
		if slices.Contains(parts, "") {
			return fmt.Errorf("mapper: flattened field path %q has an empty segment", prefixPath)
		}
		subGoElemType, err := resolveSubMessageGoType(rootDescriptor, rootGoType, prefixPath, parts, subTarget)
		if err != nil {
			return err
		}
		if _, duplicate := seenFlattens[subTarget.FullName()]; duplicate {
			return fmt.Errorf("mapper: sub-message %s is flattened more than once", subTarget.FullName())
		}
		for existingPath := range seenTargetPaths {
			if existingPath == prefixPath || strings.HasPrefix(prefixPath, existingPath+".") {
				return fmt.Errorf("mapper: flattened sub-message %q overlaps with mapped path %q", prefixPath, existingPath)
			}
		}
		seenFlattens[subTarget.FullName()] = struct{}{}

		subFields := subTarget.Message().Fields()
		for index := range subFields.Len() {
			child := subFields.Get(index)
			if _, alreadyMapped := seenTargets[child.FullName()]; alreadyMapped {
				continue
			}
			if child.Kind() == protoreflect.MessageKind && !child.IsList() && !child.IsMap() && !isWellKnownMessage(child.Message()) {
				continue
			}
			childPath := prefixPath + "." + string(child.Name())
			goChildField, ok := protoGoField(subGoElemType, child.Name())
			if !ok {
				return fmt.Errorf("mapper: generated DTO Go field for %s is missing", child.FullName())
			}
			source, ok := matchExportedField(poType, goChildField.Name)
			if !ok {
				continue
			}
			if _, usedExplicitly := explicitSources[source.Name]; usedExplicitly {
				continue
			}
			if prevTarget, usedByFlatten := flattenedSources[source.Name]; usedByFlatten {
				return fmt.Errorf("mapper: PO field %q matches multiple flattened fields (%s and %s)", source.Name, prevTarget, child.FullName())
			}
			if topField, existsOnTop := topLevelByGoName[strings.ToLower(source.Name)]; existsOnTop {
				isFormatterOwnedIdentifier := topField.FullName() == identifier.FullName() && hasResourceNameFormatter
				if !isFormatterOwnedIdentifier {
					return fmt.Errorf("mapper: PO field %q is ambiguous between top-level %s and flattened %s", source.Name, topField.FullName(), child.FullName())
				}
			}
			childParts := append(slices.Clone(parts), string(child.Name()))
			sourcePath := sourceFieldPath{
				raw:      source.Name,
				topLevel: source.Name,
				steps:    []sourcePathStep{{fieldIndex: slices.Clone(source.Index)}},
				leafType: source.Type,
			}
			projection, rootField, err := compileNestedProjection(
				rootDescriptor,
				rootGoType,
				sourcePath,
				childPath,
				childParts,
				child,
				converters,
			)
			if err != nil {
				return err
			}
			*nested = append(*nested, projection)
			nestedTopLevelTargets[rootField.FullName()] = struct{}{}
			fieldNameMap[source.Name] = ""
			seenSources[source.Name] = struct{}{}
			flattenedSources[source.Name] = child.FullName()
			seenTargets[child.FullName()] = struct{}{}
			seenTargetPaths[childPath] = struct{}{}
		}
	}
	return nil
}

func resolveSubMessageGoType(
	rootDescriptor protoreflect.MessageDescriptor,
	rootGoType reflect.Type,
	rawPath string,
	parts []string,
	target protoreflect.FieldDescriptor,
) (reflect.Type, error) {
	currentDesc := rootDescriptor
	currentGoType := rootGoType
	for index, part := range parts {
		fieldDesc := currentDesc.Fields().ByName(protoreflect.Name(part))
		if fieldDesc == nil {
			return nil, fmt.Errorf("mapper: flattened field %q segment %q does not exist on %s", rawPath, part, currentDesc.FullName())
		}
		if fieldDesc.Kind() != protoreflect.MessageKind || fieldDesc.IsList() || fieldDesc.IsMap() {
			return nil, fmt.Errorf("mapper: flattened field %q segment %q is not a singular message", rawPath, part)
		}
		if isWellKnownMessage(fieldDesc.Message()) {
			return nil, fmt.Errorf("mapper: flattened field %q cannot target well-known type %s", rawPath, fieldDesc.Message().FullName())
		}
		goField, ok := protoGoField(currentGoType, fieldDesc.Name())
		if !ok {
			return nil, fmt.Errorf("mapper: generated DTO Go field for %s is missing", fieldDesc.FullName())
		}
		if goField.Type.Kind() != reflect.Pointer ||
			goField.Type.Elem().Kind() != reflect.Struct ||
			!goField.Type.Implements(reflect.TypeFor[proto.Message]()) {
			return nil, fmt.Errorf("mapper: flattened Go field %s has unexpected type %v", fieldDesc.FullName(), goField.Type)
		}
		if index == len(parts)-1 && fieldDesc.FullName() != target.FullName() {
			return nil, fmt.Errorf("mapper: flattened field path %q resolved to %s, want %s", rawPath, fieldDesc.FullName(), target.FullName())
		}
		currentDesc = fieldDesc.Message()
		currentGoType = goField.Type.Elem()
	}
	return currentGoType, nil
}

func compileNestedProjection(
	rootDescriptor protoreflect.MessageDescriptor,
	rootGoType reflect.Type,
	source sourceFieldPath,
	rawPath string,
	parts []string,
	target protoreflect.FieldDescriptor,
	converters []copier.TypeConverter,
) (nestedFieldProjection, protoreflect.FieldDescriptor, error) {
	currentDesc := rootDescriptor
	currentGoType := rootGoType
	steps := make([]nestedStep, 0, len(parts)-1)
	var rootField protoreflect.FieldDescriptor

	for index, part := range parts {
		fieldDesc := currentDesc.Fields().ByName(protoreflect.Name(part))
		if fieldDesc == nil {
			return nestedFieldProjection{}, nil, fmt.Errorf(
				"mapper: resource field %q segment %q does not exist on %s",
				rawPath, part, currentDesc.FullName(),
			)
		}
		if index == 0 {
			rootField = fieldDesc
		}
		goField, ok := protoGoField(currentGoType, fieldDesc.Name())
		if !ok {
			return nestedFieldProjection{}, nil, fmt.Errorf(
				"mapper: generated DTO Go field for %s is missing",
				fieldDesc.FullName(),
			)
		}
		if index < len(parts)-1 {
			if fieldDesc.Kind() != protoreflect.MessageKind || fieldDesc.IsList() || fieldDesc.IsMap() {
				return nestedFieldProjection{}, nil, fmt.Errorf(
					"mapper: intermediate field %q in %q is not a singular message",
					part, rawPath,
				)
			}
			if isWellKnownMessage(fieldDesc.Message()) {
				return nestedFieldProjection{}, nil, fmt.Errorf(
					"mapper: intermediate field %q in %q cannot traverse well-known type %s",
					part, rawPath, fieldDesc.Message().FullName(),
				)
			}
			if goField.Type.Kind() != reflect.Pointer ||
				goField.Type.Elem().Kind() != reflect.Struct ||
				!goField.Type.Implements(reflect.TypeFor[proto.Message]()) {
				return nestedFieldProjection{}, nil, fmt.Errorf(
					"mapper: intermediate Go field %s has unexpected type %v",
					fieldDesc.FullName(), goField.Type,
				)
			}
			steps = append(steps, nestedStep{
				fieldIndex: slices.Clone(goField.Index),
				elemType:   goField.Type.Elem(),
			})
			currentDesc = fieldDesc.Message()
			currentGoType = goField.Type.Elem()
			continue
		}
		if fieldDesc.FullName() != target.FullName() {
			return nestedFieldProjection{}, nil, fmt.Errorf(
				"mapper: resource field path %q resolved to %s, want %s",
				rawPath, fieldDesc.FullName(), target.FullName(),
			)
		}
		compute, ok, err := compileValueProjector(source.leafType, goField.Type, converters)
		if err != nil {
			return nestedFieldProjection{}, nil, fmt.Errorf(
				"mapper: field %s from %q: %w",
				target.FullName(), source.raw, err,
			)
		}
		if !ok {
			return nestedFieldProjection{}, nil, fmt.Errorf(
				"mapper: no converter from %v to %v for %s",
				source.leafType, goField.Type, target.FullName(),
			)
		}
		return nestedFieldProjection{
			sourceSteps: source.steps,
			steps:       steps,
			leafIndex:   slices.Clone(goField.Index),
			compute:     compute,
		}, rootField, nil
	}
	return nestedFieldProjection{}, nil, fmt.Errorf("mapper: resource field path %q is empty", rawPath)
}

func compileValueProjector(
	sourceType, leafType reflect.Type,
	converters []copier.TypeConverter,
) (func(reflect.Value) (reflect.Value, bool, error), bool, error) {
	for index := len(converters) - 1; index >= 0; index-- {
		converter := converters[index]
		if reflect.TypeOf(converter.SrcType) == sourceType && reflect.TypeOf(converter.DstType) == leafType {
			invoke := converter.Fn
			return func(source reflect.Value) (reflect.Value, bool, error) {
				result, err := invoke(source.Interface())
				if err != nil {
					return reflect.Value{}, false, err
				}
				dst := reflect.ValueOf(result)
				if isDestinationAbsent(dst) {
					return reflect.Value{}, false, nil
				}
				return dst, true, nil
			}, true, nil
		}
	}
	if sourceType.AssignableTo(leafType) {
		if leafType.Implements(reflect.TypeFor[proto.Message]()) {
			return func(source reflect.Value) (reflect.Value, bool, error) {
				cloned := proto.Clone(source.Interface().(proto.Message))
				return reflect.ValueOf(cloned), true, nil
			}, true, nil
		}
		switch leafType.Kind() {
		case reflect.Pointer:
			elemType := leafType.Elem()
			return func(source reflect.Value) (reflect.Value, bool, error) {
				copied := reflect.New(elemType)
				copied.Elem().Set(source.Elem())
				return copied, true, nil
			}, true, nil
		case reflect.Slice:
			return func(source reflect.Value) (reflect.Value, bool, error) {
				copied := reflect.MakeSlice(leafType, source.Len(), source.Len())
				reflect.Copy(copied, source)
				return copied, true, nil
			}, true, nil
		case reflect.Map:
			return func(source reflect.Value) (reflect.Value, bool, error) {
				copied := reflect.MakeMapWithSize(leafType, source.Len())
				iter := source.MapRange()
				for iter.Next() {
					copied.SetMapIndex(iter.Key(), iter.Value())
				}
				return copied, true, nil
			}, true, nil
		default:
			return func(source reflect.Value) (reflect.Value, bool, error) {
				return source, true, nil
			}, true, nil
		}
	}

	if isStructToProtoPair(sourceType, leafType) {
		return compileStructToProtoProjector(sourceType, leafType, converters)
	}
	if isSliceOfStructToProtoPair(sourceType, leafType) {
		return compileSliceStructToProtoProjector(sourceType, leafType, converters)
	}
	return nil, false, nil
}

func resolveSourceFieldPath(rootType reflect.Type, dotted string) (sourceFieldPath, error) {
	parts := strings.Split(dotted, ".")
	if len(parts) == 0 || slices.Contains(parts, "") {
		return sourceFieldPath{}, fmt.Errorf("mapper: PO field path %q has an empty segment", dotted)
	}
	curType := rootType
	steps := make([]sourcePathStep, 0, len(parts))
	for index, part := range parts {
		if curType.Kind() == reflect.Pointer {
			curType = curType.Elem()
		}
		if curType.Kind() != reflect.Struct {
			return sourceFieldPath{}, fmt.Errorf("mapper: PO field path %q traverses non-struct type %v at %q", dotted, curType, part)
		}
		field, ok := curType.FieldByName(part)
		if !ok || field.PkgPath != "" {
			return sourceFieldPath{}, fmt.Errorf("mapper: PO field %q does not exist or is unexported", dotted)
		}
		steps = append(steps, sourcePathStep{fieldIndex: slices.Clone(field.Index)})
		curType = field.Type
		if index == len(parts)-1 {
			return sourceFieldPath{
				raw:      dotted,
				topLevel: parts[0],
				steps:    steps,
				leafType: curType,
				isDotted: len(parts) > 1,
			}, nil
		}
	}
	return sourceFieldPath{}, fmt.Errorf("mapper: PO field path %q is empty", dotted)
}

func dtoFieldType(dtoElem reflect.Type, name protoreflect.Name) reflect.Type {
	if field, ok := protoGoField(dtoElem, name); ok {
		return field.Type
	}
	return nil
}

func needsStructuralProjection(sourceType, destType reflect.Type, converters []copier.TypeConverter) bool {
	if destType == nil || typesMappable(sourceType, destType, converters) {
		return false
	}
	return isStructToProtoPair(sourceType, destType) || isSliceOfStructToProtoPair(sourceType, destType)
}

func isCustomProtoMessageType(t reflect.Type) bool {
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Struct {
		return false
	}
	if !t.Implements(reflect.TypeFor[proto.Message]()) {
		return false
	}
	msg := reflect.New(t.Elem()).Interface().(proto.Message)
	return !isWellKnownMessage(msg.ProtoReflect().Descriptor())
}

func isPlainStructOrPtr(t reflect.Type) bool {
	if t == nil {
		return false
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct
}

func isStructToProtoPair(sourceType, destType reflect.Type) bool {
	return isPlainStructOrPtr(sourceType) && isCustomProtoMessageType(destType) && !sourceType.Implements(reflect.TypeFor[proto.Message]())
}

func isSliceOfStructToProtoPair(sourceType, destType reflect.Type) bool {
	if sourceType == nil || destType == nil || sourceType.Kind() != reflect.Slice || destType.Kind() != reflect.Slice {
		return false
	}
	return isStructToProtoPair(sourceType.Elem(), destType.Elem())
}

func compileStructToProtoProjector(
	sourceType, destType reflect.Type,
	converters []copier.TypeConverter,
) (func(reflect.Value) (reflect.Value, bool, error), bool, error) {
	isPtr := sourceType.Kind() == reflect.Pointer
	srcStruct := sourceType
	if isPtr {
		srcStruct = sourceType.Elem()
	}
	dstElem := destType.Elem()
	desc := reflect.New(dstElem).Interface().(proto.Message).ProtoReflect().Descriptor()

	type childProj struct {
		srcIndex []int
		dstIndex []int
		compute  func(reflect.Value) (reflect.Value, bool, error)
	}
	children := make([]childProj, 0)
	fields := desc.Fields()
	for i := range fields.Len() {
		fdesc := fields.Get(i)
		dstField, ok := protoGoField(dstElem, fdesc.Name())
		if !ok {
			continue
		}
		srcField, matched, err := matchExportedFieldUnique(srcStruct, dstField.Name)
		if err != nil {
			return nil, false, err
		}
		if !matched {
			continue
		}
		comp, ok, err := compileValueProjector(srcField.Type, dstField.Type, converters)
		if err != nil {
			return nil, false, fmt.Errorf("sub-field %s: %w", fdesc.FullName(), err)
		}
		if !ok {
			return nil, false, fmt.Errorf("no converter from %v to %v for sub-field %s", srcField.Type, dstField.Type, fdesc.FullName())
		}
		children = append(children, childProj{
			srcIndex: slices.Clone(srcField.Index),
			dstIndex: slices.Clone(dstField.Index),
			compute:  comp,
		})
	}
	if len(children) == 0 {
		return nil, false, nil
	}

	return func(source reflect.Value) (reflect.Value, bool, error) {
		if isPtr {
			if source.IsNil() {
				return reflect.Value{}, false, nil
			}
			source = source.Elem()
		}
		dstPtr := reflect.New(dstElem)
		dstVal := dstPtr.Elem()
		anySet := false
		for _, child := range children {
			sv, ok := fieldByIndexIfPresent(source, child.srcIndex)
			if !ok || isSourceAbsent(sv) {
				continue
			}
			dv, present, err := child.compute(sv)
			if err != nil {
				return reflect.Value{}, false, err
			}
			if !present {
				continue
			}
			dstVal.FieldByIndex(child.dstIndex).Set(dv)
			anySet = true
		}
		if !anySet && !isPtr {
			return reflect.Value{}, false, nil
		}
		return dstPtr, true, nil
	}, true, nil
}

func compileSliceStructToProtoProjector(
	sourceType, destType reflect.Type,
	converters []copier.TypeConverter,
) (func(reflect.Value) (reflect.Value, bool, error), bool, error) {
	elemComp, ok, err := compileStructToProtoProjector(sourceType.Elem(), destType.Elem(), converters)
	if err != nil || !ok {
		return nil, ok, err
	}
	return func(source reflect.Value) (reflect.Value, bool, error) {
		if source.Len() == 0 {
			return reflect.Value{}, false, nil
		}
		out := reflect.MakeSlice(destType, 0, source.Len())
		for i := range source.Len() {
			elem := source.Index(i)
			if elem.Kind() == reflect.Pointer && elem.IsNil() {
				continue
			}
			projected, present, err := elemComp(elem)
			if err != nil {
				return reflect.Value{}, false, fmt.Errorf("index %d: %w", i, err)
			}
			if !present {
				projected = reflect.New(destType.Elem().Elem())
			}
			out = reflect.Append(out, projected)
		}
		if out.Len() == 0 {
			return reflect.Value{}, false, nil
		}
		return out, true, nil
	}, true, nil
}

func matchExportedFieldUnique(structType reflect.Type, targetName string) (reflect.StructField, bool, error) {
	if field, ok := structType.FieldByName(targetName); ok && field.PkgPath == "" {
		return field, true, nil
	}
	var matches []reflect.StructField
	for field := range structType.Fields() {
		if field.PkgPath != "" || !token.IsExported(field.Name) {
			continue
		}
		if strings.EqualFold(field.Name, targetName) {
			matches = append(matches, field)
		}
	}
	if len(matches) == 0 {
		return reflect.StructField{}, false, nil
	}
	if len(matches) > 1 {
		return reflect.StructField{}, false, fmt.Errorf("ambiguous field match for %q on %v", targetName, structType)
	}
	return matches[0], true, nil
}

func applyNestedProjections(
	dtoElem, poElem reflect.Value,
	projections []nestedFieldProjection,
) error {
	for _, projection := range projections {
		source, ok := evalSourcePath(poElem, projection.sourceSteps)
		if !ok || isSourceAbsent(source) {
			continue
		}
		destination, present, err := projection.compute(source)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		current := dtoElem
		for _, step := range projection.steps {
			subPtr := current.FieldByIndex(step.fieldIndex)
			if subPtr.IsNil() {
				subPtr.Set(reflect.New(step.elemType))
			}
			current = subPtr.Elem()
		}
		current.FieldByIndex(projection.leafIndex).Set(destination)
	}
	return nil
}

func evalSourcePath(root reflect.Value, steps []sourcePathStep) (reflect.Value, bool) {
	cur := root
	for _, step := range steps {
		if cur.Kind() == reflect.Pointer {
			if cur.IsNil() {
				return reflect.Value{}, false
			}
			cur = cur.Elem()
		}
		var ok bool
		cur, ok = fieldByIndexIfPresent(cur, step.fieldIndex)
		if !ok {
			return reflect.Value{}, false
		}
	}
	return cur, true
}

func fieldByIndexIfPresent(value reflect.Value, index []int) (reflect.Value, bool) {
	if len(index) == 1 {
		return value.Field(index[0]), true
	}
	for _, step := range index {
		if value.Kind() == reflect.Pointer {
			if value.IsNil() {
				return reflect.Value{}, false
			}
			value = value.Elem()
		}
		value = value.Field(step)
	}
	return value, true
}

func isSourceAbsent(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		return value.IsNil()
	case reflect.Slice, reflect.Map:
		return value.Len() == 0
	default:
		return value.IsZero()
	}
}

func isDestinationAbsent(value reflect.Value) bool {
	if !value.IsValid() {
		return true
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		return value.IsNil()
	case reflect.Slice, reflect.Map:
		return value.Len() == 0
	default:
		return false
	}
}

func isWellKnownMessage(descriptor protoreflect.MessageDescriptor) bool {
	return strings.HasPrefix(string(descriptor.FullName()), "google.protobuf.")
}

func validateAndWrapConverters(converters []copier.TypeConverter) ([]copier.TypeConverter, error) {
	wrapped := make([]copier.TypeConverter, len(converters))
	for index, converter := range converters {
		if converter.Fn == nil || converter.SrcType == nil || converter.DstType == nil {
			return nil, fmt.Errorf("mapper: converter %d is incomplete", index)
		}
		destination := reflect.TypeOf(converter.DstType)
		invoke := converter.Fn
		wrapped[index] = copier.TypeConverter{
			SrcType: converter.SrcType,
			DstType: converter.DstType,
			Fn: func(source any) (result any, err error) {
				defer func() {
					if recovered := recover(); recovered != nil {
						result = nil
						err = fmt.Errorf("converter panic: %v", recovered)
					}
				}()
				result, err = invoke(source)
				if err != nil {
					return nil, err
				}
				if result == nil || !reflect.TypeOf(result).AssignableTo(destination) {
					return nil, fmt.Errorf("converter returned %T, want %v", result, destination)
				}
				return result, nil
			},
		}
	}
	return wrapped, nil
}

func copyWithRecovery(destination, source any, option copier.Option) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("copy panic: %v", recovered)
		}
	}()
	return copier.CopyWithOption(destination, source, option)
}

func isNilFieldPath(path FieldPath) bool {
	if path == nil {
		return true
	}
	value := reflect.ValueOf(path)
	return value.Kind() == reflect.Pointer && value.IsNil()
}
