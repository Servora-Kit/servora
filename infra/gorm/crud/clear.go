package crud

import (
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// ClearBinding customizes how a cleared WriteMask field maps into a GORM map[string]any Updates entry.
type ClearBinding struct {
	path     string
	column   string
	hasValue bool
	value    any
}

// RenameClear maps a cleared resource field path to a differently named SQL column cleared to NULL.
func RenameClear(path FieldPath, column string) ClearBinding {
	return ClearBinding{path: fieldPathString(path), column: strings.TrimSpace(column)}
}

// ClearValue maps a cleared resource field path to its same-name SQL column set to value instead of NULL.
func ClearValue(path FieldPath, value any) ClearBinding {
	return ClearBinding{path: fieldPathString(path), hasValue: true, value: value}
}

// RenameClearValue maps a cleared resource field path to a differently named SQL column set to value.
func RenameClearValue(path FieldPath, column string, value any) ClearBinding {
	return ClearBinding{path: fieldPathString(path), column: strings.TrimSpace(column), hasValue: true, value: value}
}

// ClearHelper resolves absent fields in PreparedUpdate.WriteMask() into explicit column->value entries
// suitable for GORM's db.Updates(map[string]any) (which unlike struct Updates preserves NULL and zero values).
type ClearHelper struct {
	bindings map[string]ClearBinding
}

// NewClearHelper constructs an immutable ClearHelper.
func NewClearHelper(bindings ...ClearBinding) (*ClearHelper, error) {
	m := make(map[string]ClearBinding, len(bindings))
	for _, b := range bindings {
		if b.path == "" {
			return nil, fmt.Errorf("gormcrud: clear binding path is empty")
		}
		if _, dup := m[b.path]; dup {
			return nil, fmt.Errorf("gormcrud: duplicate clear binding for %q", b.path)
		}
		if b.column != "" && !safeColumnPattern.MatchString(b.column) {
			return nil, fmt.Errorf("gormcrud: invalid clear column %q", b.column)
		}
		m[b.path] = b
	}
	return &ClearHelper{bindings: m}, nil
}

// ClearMap returns a map[string]any containing NULL or configured default values for every field in writeMask
// that is absent on resource.
func (h *ClearHelper) ClearMap(resource proto.Message, writeMask *fieldmaskpb.FieldMask) (map[string]any, error) {
	out := make(map[string]any)
	if resource == nil || !resource.ProtoReflect().IsValid() || writeMask == nil {
		return out, nil
	}
	msg := resource.ProtoReflect()
	for _, path := range writeMask.GetPaths() {
		field, present, err := resolveProtoLeafPresence(msg, path)
		if err != nil {
			return nil, err
		}
		if present || field.IsList() || field.IsMap() {
			continue
		}
		col := string(field.Name())
		var clearVal any
		if b, ok := h.bindings[path]; ok {
			if b.column != "" {
				col = b.column
			}
			if b.hasValue {
				clearVal = b.value
			}
		}
		out[col] = clearVal
	}
	return out, nil
}

func resolveProtoLeafPresence(msg protoreflect.Message, path string) (protoreflect.FieldDescriptor, bool, error) {
	parts := strings.Split(path, ".")
	cur := msg
	for i, part := range parts {
		field := cur.Descriptor().Fields().ByName(protoreflect.Name(part))
		if field == nil {
			return nil, false, fmt.Errorf("gormcrud: unknown write_mask field %q", path)
		}
		if i == len(parts)-1 {
			if field.HasPresence() {
				return field, cur.Has(field), nil
			}
			return field, cur.Get(field).IsValid() && !isZeroProtoScalar(field, cur.Get(field)), nil
		}
		if !cur.Has(field) {
			return resolveDescriptorLeaf(field.Message(), parts[i+1:])
		}
		cur = cur.Get(field).Message()
	}
	return nil, false, fmt.Errorf("gormcrud: empty write_mask path")
}

func resolveDescriptorLeaf(desc protoreflect.MessageDescriptor, parts []string) (protoreflect.FieldDescriptor, bool, error) {
	cur := desc
	for i, part := range parts {
		field := cur.Fields().ByName(protoreflect.Name(part))
		if field == nil {
			return nil, false, fmt.Errorf("gormcrud: unknown nested field %q", part)
		}
		if i == len(parts)-1 {
			return field, false, nil
		}
		cur = field.Message()
	}
	return nil, false, fmt.Errorf("gormcrud: empty nested path")
}

func isZeroProtoScalar(field protoreflect.FieldDescriptor, val protoreflect.Value) bool {
	switch field.Kind() {
	case protoreflect.BoolKind:
		return !val.Bool()
	case protoreflect.StringKind:
		return val.String() == ""
	case protoreflect.BytesKind:
		return len(val.Bytes()) == 0
	case protoreflect.EnumKind:
		return val.Enum() == 0
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return val.Int() == 0
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return val.Uint() == 0
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return val.Float() == 0
	default:
		return false
	}
}
