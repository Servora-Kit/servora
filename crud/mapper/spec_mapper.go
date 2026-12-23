package mapper

import (
	"fmt"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jinzhu/copier"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SpecOption configures a SpecMapper before immutable construction.
type SpecOption interface {
	applySpec(*specMapperOptions) error
}

type specOptionFunc func(*specMapperOptions) error

func (f specOptionFunc) applySpec(o *specMapperOptions) error { return f(o) }

type specFieldMapping struct {
	specField string
	field     FieldPath
}

type specHookOption struct {
	dtoType  reflect.Type
	specType reflect.Type
	invoke   func(proto.Message, any) error
}

type specMapperOptions struct {
	converters   []copier.TypeConverter
	mappings     []specFieldMapping
	ignoreFields map[string]struct{}
	hooks        []specHookOption
}

// WithSpecFieldMapping maps a top-level Spec field to a generated top-level or nested singular-message resource field.
func WithSpecFieldMapping(specField string, resourceField FieldPath) SpecOption {
	return specOptionFunc(func(o *specMapperOptions) error {
		if strings.TrimSpace(specField) == "" {
			return fmt.Errorf("spec mapper: spec field name is empty")
		}
		if isNilFieldPath(resourceField) {
			return fmt.Errorf("spec mapper: resource field path is nil")
		}
		o.mappings = append(o.mappings, specFieldMapping{specField: specField, field: resourceField})
		return nil
	})
}

// WithSpecIgnoreFields excludes internal Spec fields (e.g. Kubernetes SecretRef managed separately)
// from construction-time completeness validation.
func WithSpecIgnoreFields(specFields ...string) SpecOption {
	cloned := slices.Clone(specFields)
	return specOptionFunc(func(o *specMapperOptions) error {
		if len(cloned) == 0 {
			return fmt.Errorf("spec mapper: WithSpecIgnoreFields requires at least one field")
		}
		if o.ignoreFields == nil {
			o.ignoreFields = make(map[string]struct{}, len(cloned))
		}
		for _, f := range cloned {
			if strings.TrimSpace(f) == "" {
				return fmt.Errorf("spec mapper: ignored field name is empty")
			}
			o.ignoreFields[f] = struct{}{}
		}
		return nil
	})
}

// WithSpecConverters appends explicit Proto-to-Spec converters.
func WithSpecConverters(converters ...TypeConverter) SpecOption {
	cloned := slices.Clone(converters)
	return specOptionFunc(func(o *specMapperOptions) error {
		for index, c := range cloned {
			if c.Fn == nil || c.SrcType == nil || c.DstType == nil {
				return fmt.Errorf("spec mapper: converter %d is incomplete", index)
			}
		}
		o.converters = append(o.converters, cloned...)
		return nil
	})
}

// WithSpecEnum registers Proto enum E -> storage type S converters (covering E, *E -> S, *S).
func WithSpecEnum[E ~int32, S any](toStorage func(E) (S, error)) SpecOption {
	return specOptionFunc(func(o *specMapperOptions) error {
		if toStorage == nil {
			return fmt.Errorf("spec mapper: enum converter is nil")
		}
		var zeroE E
		var zeroS S
		dstType := reflect.TypeFor[S]()
		o.converters = append(o.converters,
			copier.TypeConverter{
				SrcType: zeroE,
				DstType: zeroS,
				Fn: func(src any) (any, error) {
					return toStorage(src.(E))
				},
			},
			copier.TypeConverter{
				SrcType: (*E)(nil),
				DstType: zeroS,
				Fn: func(src any) (any, error) {
					p := src.(*E)
					if p == nil {
						return zeroS, nil
					}
					return toStorage(*p)
				},
			},
		)
		if dstType.Kind() != reflect.Pointer {
			o.converters = append(o.converters,
				copier.TypeConverter{
					SrcType: zeroE,
					DstType: (*S)(nil),
					Fn: func(src any) (any, error) {
						v, err := toStorage(src.(E))
						if err != nil {
							return nil, err
						}
						return &v, nil
					},
				},
				copier.TypeConverter{
					SrcType: (*E)(nil),
					DstType: (*S)(nil),
					Fn: func(src any) (any, error) {
						p := src.(*E)
						if p == nil {
							return (*S)(nil), nil
						}
						v, err := toStorage(*p)
						if err != nil {
							return nil, err
						}
						return &v, nil
					},
				},
			)
		}
		return nil
	})
}

// WithPostToSpecHook adds a deterministic post-conversion hook executed after structural mapping.
func WithPostToSpecHook[DTO proto.Message, Spec any](hook func(DTO, *Spec) error) SpecOption {
	return specOptionFunc(func(o *specMapperOptions) error {
		if hook == nil {
			return fmt.Errorf("spec mapper: post hook is nil")
		}
		o.hooks = append(o.hooks, specHookOption{
			dtoType:  reflect.TypeFor[DTO](),
			specType: reflect.TypeFor[Spec](),
			invoke: func(dto proto.Message, specPtr any) error {
				return hook(dto.(DTO), specPtr.(*Spec))
			},
		})
		return nil
	})
}

type specFieldAssignment struct {
	srcSteps []sourcePathStep
	dstIndex []int
	convert  func(reflect.Value) (reflect.Value, bool, error)
}

// SpecMapper performs construction-time statically validated structural conversion from Proto DTO to Go Spec structs.
type SpecMapper[DTO proto.Message, Spec any] struct {
	dtoType     reflect.Type
	specType    reflect.Type
	assignments []specFieldAssignment
	hooks       []specHookOption
}

// NewSpecMapper validates that every non-ignored exported field of Spec maps cleanly from DTO.
func NewSpecMapper[DTO proto.Message, Spec any](opts ...SpecOption) (*SpecMapper[DTO, Spec], error) {
	dtoType := reflect.TypeFor[DTO]()
	if dtoType.Kind() != reflect.Pointer || !dtoType.Implements(reflect.TypeFor[proto.Message]()) {
		return nil, fmt.Errorf("spec mapper: DTO %v must be a protobuf message pointer", dtoType)
	}
	specType := reflect.TypeFor[Spec]()
	if specType.Kind() != reflect.Struct {
		return nil, fmt.Errorf("spec mapper: Spec %v must be a non-pointer struct", specType)
	}

	cfg := specMapperOptions{
		converters:   builtinSpecConverters(),
		ignoreFields: map[string]struct{}{},
	}
	for index, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("spec mapper: option %d is nil", index)
		}
		if err := opt.applySpec(&cfg); err != nil {
			return nil, err
		}
	}
	converters, err := validateAndWrapConverters(cfg.converters)
	if err != nil {
		return nil, err
	}
	for index, hook := range cfg.hooks {
		if hook.dtoType != dtoType || hook.specType != specType {
			return nil, fmt.Errorf("spec mapper: post hook %d has types (%v, %v), want (%v, %v)", index, hook.dtoType, hook.specType, dtoType, specType)
		}
	}

	dtoElem := dtoType.Elem()
	desc := reflect.New(dtoElem).Interface().(DTO).ProtoReflect().Descriptor()

	explicitBySpec := make(map[string]FieldPath, len(cfg.mappings))
	for _, m := range cfg.mappings {
		if _, dup := explicitBySpec[m.specField]; dup {
			return nil, fmt.Errorf("spec mapper: spec field %q is mapped more than once", m.specField)
		}
		if _, ok := specType.FieldByName(m.specField); !ok {
			return nil, fmt.Errorf("spec mapper: spec field %q does not exist on %v", m.specField, specType)
		}
		explicitBySpec[m.specField] = m.field
	}
	for ignored := range cfg.ignoreFields {
		if _, ok := specType.FieldByName(ignored); !ok {
			return nil, fmt.Errorf("spec mapper: ignored field %q does not exist on %v", ignored, specType)
		}
	}

	assignments, err := compileProtoStructToSpecPlan(desc, dtoElem, specType, explicitBySpec, cfg.ignoreFields, converters, "")
	if err != nil {
		return nil, err
	}

	return &SpecMapper[DTO, Spec]{
		dtoType:     dtoType,
		specType:    specType,
		assignments: assignments,
		hooks:       slices.Clone(cfg.hooks),
	}, nil
}

// TryToSpec converts dto into Spec, returning an error if dto is nil or any converter/hook fails.
func (m *SpecMapper[DTO, Spec]) TryToSpec(dto DTO) (Spec, error) {
	var zero Spec
	if !dto.ProtoReflect().IsValid() {
		return zero, fmt.Errorf("spec mapper: DTO is nil")
	}
	dstVal := reflect.New(m.specType)
	srcElem := reflect.ValueOf(dto).Elem()
	if err := applySpecAssignments(srcElem, dstVal.Elem(), m.assignments); err != nil {
		return zero, err
	}
	specPtr := dstVal.Interface().(*Spec)
	for index, hook := range m.hooks {
		if err := hook.invoke(dto, specPtr); err != nil {
			return zero, fmt.Errorf("spec mapper: post hook %d: %w", index, err)
		}
	}
	return *specPtr, nil
}

// ToSpec converts dto into Spec and panics if TryToSpec returns an error.
func (m *SpecMapper[DTO, Spec]) ToSpec(dto DTO) Spec {
	spec, err := m.TryToSpec(dto)
	if err != nil {
		panic("spec mapper: ToSpec: " + err.Error())
	}
	return spec
}

func compileProtoStructToSpecPlan(
	protoDesc protoreflect.MessageDescriptor,
	protoElem reflect.Type,
	specType reflect.Type,
	explicitBySpec map[string]FieldPath,
	ignoreFields map[string]struct{},
	converters []copier.TypeConverter,
	prefix string,
) ([]specFieldAssignment, error) {
	assignments := make([]specFieldAssignment, 0, specType.NumField())
	for field := range specType.Fields() {
		if field.PkgPath != "" || !token.IsExported(field.Name) {
			continue
		}
		fullName := field.Name
		if prefix != "" {
			fullName = prefix + "." + field.Name
		}
		if _, ignored := ignoreFields[field.Name]; ignored && prefix == "" {
			continue
		}
		if _, ignored := ignoreFields[fullName]; ignored {
			continue
		}

		var srcSteps []sourcePathStep
		var srcType reflect.Type

		if fp, ok := explicitBySpec[field.Name]; ok && prefix == "" {
			steps, resolvedType, err := resolveProtoFieldPathSteps(protoDesc, protoElem, fp)
			if err != nil {
				return nil, fmt.Errorf("spec mapper: %s: %w", fullName, err)
			}
			srcSteps = steps
			srcType = resolvedType
		} else {
			goField, matched, err := matchProtoFieldForSpecField(protoDesc, protoElem, field.Name)
			if err != nil {
				return nil, fmt.Errorf("spec mapper: %s: %w", fullName, err)
			}
			if !matched {
				return nil, fmt.Errorf("spec mapper: exported spec field %q on %v has no matching field on %s (use WithSpecFieldMapping or WithSpecIgnoreFields)", fullName, specType, protoDesc.FullName())
			}
			srcSteps = []sourcePathStep{{fieldIndex: slices.Clone(goField.Index)}}
			srcType = goField.Type
		}

		conv, err := compileProtoToSpecConverter(srcType, field.Type, ignoreFields, converters, fullName)
		if err != nil {
			return nil, fmt.Errorf("spec mapper: %s: %w", fullName, err)
		}
		assignments = append(assignments, specFieldAssignment{
			srcSteps: srcSteps,
			dstIndex: slices.Clone(field.Index),
			convert:  conv,
		})
	}
	return assignments, nil
}

func resolveProtoFieldPathSteps(
	rootDesc protoreflect.MessageDescriptor,
	rootElem reflect.Type,
	fp FieldPath,
) ([]sourcePathStep, reflect.Type, error) {
	rawPath := fp.String()
	parts := strings.Split(rawPath, ".")
	if len(parts) == 0 || slices.Contains(parts, "") {
		return nil, nil, fmt.Errorf("invalid resource field path %q", rawPath)
	}
	curDesc := rootDesc
	curElem := rootElem
	steps := make([]sourcePathStep, 0, len(parts))
	for i, part := range parts {
		fdesc := curDesc.Fields().ByName(protoreflect.Name(part))
		if fdesc == nil {
			return nil, nil, fmt.Errorf("field path %q segment %q not found on %s", rawPath, part, curDesc.FullName())
		}
		goField, ok := protoGoField(curElem, fdesc.Name())
		if !ok {
			return nil, nil, fmt.Errorf("generated Go field for %s is missing", fdesc.FullName())
		}
		steps = append(steps, sourcePathStep{fieldIndex: slices.Clone(goField.Index)})
		if i == len(parts)-1 {
			return steps, goField.Type, nil
		}
		if fdesc.Kind() != protoreflect.MessageKind || fdesc.IsList() || fdesc.IsMap() || isWellKnownMessage(fdesc.Message()) {
			return nil, nil, fmt.Errorf("intermediate segment %q in %q is not a singular custom message", part, rawPath)
		}
		curDesc = fdesc.Message()
		curElem = goField.Type.Elem()
	}
	return nil, nil, fmt.Errorf("empty resource field path")
}

func matchProtoFieldForSpecField(
	desc protoreflect.MessageDescriptor,
	protoElem reflect.Type,
	specFieldName string,
) (reflect.StructField, bool, error) {
	var matches []reflect.StructField
	fields := desc.Fields()
	for i := range fields.Len() {
		fdesc := fields.Get(i)
		goField, ok := protoGoField(protoElem, fdesc.Name())
		if !ok {
			continue
		}
		if goField.Name == specFieldName {
			return goField, true, nil
		}
		if strings.EqualFold(goField.Name, specFieldName) {
			matches = append(matches, goField)
		}
	}
	if len(matches) == 0 {
		return reflect.StructField{}, false, nil
	}
	if len(matches) > 1 {
		return reflect.StructField{}, false, fmt.Errorf("spec field %q ambiguously matches multiple proto fields on %s", specFieldName, desc.FullName())
	}
	return matches[0], true, nil
}

func compileProtoToSpecConverter(
	srcType, dstType reflect.Type,
	ignoreFields map[string]struct{},
	converters []copier.TypeConverter,
	fieldPath string,
) (func(reflect.Value) (reflect.Value, bool, error), error) {
	for index := len(converters) - 1; index >= 0; index-- {
		c := converters[index]
		if reflect.TypeOf(c.SrcType) == srcType && reflect.TypeOf(c.DstType) == dstType {
			invoke := c.Fn
			return func(src reflect.Value) (reflect.Value, bool, error) {
				res, err := invoke(src.Interface())
				if err != nil {
					return reflect.Value{}, false, err
				}
				dv := reflect.ValueOf(res)
				if !dv.IsValid() {
					return reflect.Value{}, false, nil
				}
				return dv, true, nil
			}, nil
		}
	}

	// Proto *SubMsg -> *SubSpec or SubSpec
	if isCustomProtoMessageType(srcType) && isPlainStructOrPtr(dstType) && !dstType.Implements(reflect.TypeFor[proto.Message]()) {
		dstIsPtr := dstType.Kind() == reflect.Pointer
		dstStruct := dstType
		if dstIsPtr {
			dstStruct = dstType.Elem()
		}
		subDesc := reflect.New(srcType.Elem()).Interface().(proto.Message).ProtoReflect().Descriptor()
		childPlan, err := compileProtoStructToSpecPlan(subDesc, srcType.Elem(), dstStruct, nil, ignoreFields, converters, fieldPath)
		if err != nil {
			return nil, err
		}
		return func(src reflect.Value) (reflect.Value, bool, error) {
			if src.IsNil() {
				return reflect.Value{}, false, nil
			}
			dstPtr := reflect.New(dstStruct)
			if err := applySpecAssignments(src.Elem(), dstPtr.Elem(), childPlan); err != nil {
				return reflect.Value{}, false, err
			}
			if dstIsPtr {
				return dstPtr, true, nil
			}
			return dstPtr.Elem(), true, nil
		}, nil
	}

	// Proto []*ElemProto -> []ElemSpec or []*ElemSpec
	if srcType.Kind() == reflect.Slice && dstType.Kind() == reflect.Slice &&
		isCustomProtoMessageType(srcType.Elem()) && isPlainStructOrPtr(dstType.Elem()) &&
		!dstType.Elem().Implements(reflect.TypeFor[proto.Message]()) {
		elemConv, err := compileProtoToSpecConverter(srcType.Elem(), dstType.Elem(), ignoreFields, converters, fieldPath)
		if err != nil {
			return nil, err
		}
		return func(src reflect.Value) (reflect.Value, bool, error) {
			if src.Len() == 0 {
				return reflect.Value{}, false, nil
			}
			out := reflect.MakeSlice(dstType, 0, src.Len())
			for i := range src.Len() {
				item := src.Index(i)
				if item.IsNil() {
					continue
				}
				dv, ok, err := elemConv(item)
				if err != nil {
					return reflect.Value{}, false, fmt.Errorf("index %d: %w", i, err)
				}
				if !ok {
					dv = reflect.Zero(dstType.Elem())
				}
				out = reflect.Append(out, dv)
			}
			if out.Len() == 0 {
				return reflect.Value{}, false, nil
			}
			return out, true, nil
		}, nil
	}

	// Direct assignable types (scalars, slices, maps) with deep clone isolation.
	if srcType.AssignableTo(dstType) {
		switch dstType.Kind() {
		case reflect.Pointer:
			elem := dstType.Elem()
			return func(src reflect.Value) (reflect.Value, bool, error) {
				if src.IsNil() {
					return reflect.Value{}, false, nil
				}
				cp := reflect.New(elem)
				cp.Elem().Set(src.Elem())
				return cp, true, nil
			}, nil
		case reflect.Slice:
			return func(src reflect.Value) (reflect.Value, bool, error) {
				if src.Len() == 0 {
					return reflect.Value{}, false, nil
				}
				cp := reflect.MakeSlice(dstType, src.Len(), src.Len())
				reflect.Copy(cp, src)
				return cp, true, nil
			}, nil
		case reflect.Map:
			return func(src reflect.Value) (reflect.Value, bool, error) {
				if src.Len() == 0 {
					return reflect.Value{}, false, nil
				}
				cp := reflect.MakeMapWithSize(dstType, src.Len())
				iter := src.MapRange()
				for iter.Next() {
					cp.SetMapIndex(iter.Key(), iter.Value())
				}
				return cp, true, nil
			}, nil
		default:
			return func(src reflect.Value) (reflect.Value, bool, error) {
				return src, true, nil
			}, nil
		}
	}

	// Pointer <-> Value same underlying type (e.g. *string -> string, string -> *string, *bool -> bool, bool -> *bool)
	if srcType.Kind() == reflect.Pointer && srcType.Elem().AssignableTo(dstType) {
		return func(src reflect.Value) (reflect.Value, bool, error) {
			if src.IsNil() {
				return reflect.Value{}, false, nil
			}
			return src.Elem(), true, nil
		}, nil
	}
	if dstType.Kind() == reflect.Pointer && srcType.AssignableTo(dstType.Elem()) {
		elem := dstType.Elem()
		return func(src reflect.Value) (reflect.Value, bool, error) {
			cp := reflect.New(elem)
			cp.Elem().Set(src)
			return cp, true, nil
		}, nil
	}

	return nil, fmt.Errorf("no converter from %v to %v", srcType, dstType)
}

func applySpecAssignments(srcElem, dstElem reflect.Value, assignments []specFieldAssignment) error {
	for _, a := range assignments {
		sv, ok := evalSourcePath(srcElem, a.srcSteps)
		if !ok {
			continue
		}
		dv, present, err := a.convert(sv)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		dstElem.FieldByIndex(a.dstIndex).Set(dv)
	}
	return nil
}

func builtinSpecConverters() []copier.TypeConverter {
	return []copier.TypeConverter{
		{
			SrcType: (*timestamppb.Timestamp)(nil), DstType: time.Time{},
			Fn: func(src any) (any, error) {
				ts := src.(*timestamppb.Timestamp)
				if ts == nil {
					return time.Time{}, nil
				}
				return ts.AsTime(), nil
			},
		},
		{
			SrcType: (*timestamppb.Timestamp)(nil), DstType: (*time.Time)(nil),
			Fn: func(src any) (any, error) {
				ts := src.(*timestamppb.Timestamp)
				if ts == nil {
					return (*time.Time)(nil), nil
				}
				t := ts.AsTime()
				return &t, nil
			},
		},
		{
			SrcType: (*durationpb.Duration)(nil), DstType: time.Duration(0),
			Fn: func(src any) (any, error) {
				d := src.(*durationpb.Duration)
				if d == nil {
					return time.Duration(0), nil
				}
				return d.AsDuration(), nil
			},
		},
		{
			SrcType: (*durationpb.Duration)(nil), DstType: (*time.Duration)(nil),
			Fn: func(src any) (any, error) {
				d := src.(*durationpb.Duration)
				if d == nil {
					return (*time.Duration)(nil), nil
				}
				v := d.AsDuration()
				return &v, nil
			},
		},
	}
}
