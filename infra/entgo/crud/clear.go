package crud

import (
	"fmt"
	"reflect"
	"strings"

	"entgo.io/ent"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// ClearMutation is the Ent mutation surface used by ClearHelper.
// Every generated Ent mutation implements ent.Mutation, which satisfies ClearMutation.
type ClearMutation interface {
	ClearField(string) error
	SetField(string, ent.Value) error
}

// ClearBinding configures one non-default masked-absent storage representation.
type ClearBinding struct {
	path       string
	descriptor protoreflect.FieldDescriptor
	action     func(ClearMutation) error
	err        error
}

// RenameClear maps one resource field's Clear intent to a differently named nullable Ent column.
func RenameClear(path FieldPath, column string) ClearBinding {
	binding := ClearBinding{path: fieldPathString(path), descriptor: fieldPathDescriptor(path)}
	if strings.TrimSpace(column) == "" {
		binding.err = fmt.Errorf("backend column is empty")
		return binding
	}
	binding.action = func(mutation ClearMutation) error { return mutation.ClearField(column) }
	return binding
}

// ClearValue maps one top-level resource field's Clear intent to a non-null default column value.
func ClearValue(path FieldPath, value ent.Value) ClearBinding {
	rawPath := fieldPathString(path)
	binding := ClearBinding{path: rawPath, descriptor: fieldPathDescriptor(path)}
	if strings.Contains(rawPath, ".") {
		binding.err = fmt.Errorf("nested field %q requires RenameClearValue", rawPath)
		return binding
	}
	binding.action = func(mutation ClearMutation) error { return mutation.SetField(rawPath, value) }
	return binding
}

// RenameClearValue maps one resource field's Clear intent to a named Ent column value.
func RenameClearValue(path FieldPath, column string, value ent.Value) ClearBinding {
	binding := ClearBinding{path: fieldPathString(path), descriptor: fieldPathDescriptor(path)}
	if strings.TrimSpace(column) == "" {
		binding.err = fmt.Errorf("backend column is empty")
		return binding
	}
	binding.action = func(mutation ClearMutation) error { return mutation.SetField(column, value) }
	return binding
}

// ClearCustom maps one resource field's Clear intent to repository-owned typed mutation logic.
func ClearCustom[M ClearMutation](path FieldPath, fn func(M) error) ClearBinding {
	binding := ClearBinding{path: fieldPathString(path), descriptor: fieldPathDescriptor(path)}
	if fn == nil {
		binding.err = fmt.Errorf("custom clear action is nil")
		return binding
	}
	targetType := reflect.TypeFor[M]()
	binding.action = func(mutation ClearMutation) error {
		typed, ok := mutation.(M)
		if !ok {
			return fmt.Errorf("clear mutation has type %T, want %v", mutation, targetType)
		}
		return fn(typed)
	}
	return binding
}

// ClearHelper is an immutable masked-absent Clear contract for Ent mutations.
type ClearHelper struct {
	overrides map[string]func(ClearMutation) error
}

// NewClearHelper validates and freezes rename and clear-value overrides.
func NewClearHelper(bindings ...ClearBinding) (*ClearHelper, error) {
	helper := &ClearHelper{overrides: make(map[string]func(ClearMutation) error, len(bindings))}
	for index, binding := range bindings {
		if binding.err != nil {
			return nil, fmt.Errorf("entcrud: clear binding %d: %w", index, binding.err)
		}
		if strings.TrimSpace(binding.path) == "" || binding.descriptor == nil {
			return nil, fmt.Errorf("entcrud: clear binding %d resource field is invalid", index)
		}
		if binding.action == nil {
			return nil, fmt.Errorf("entcrud: clear binding %d action is nil", index)
		}
		if _, duplicate := helper.overrides[binding.path]; duplicate {
			return nil, fmt.Errorf("entcrud: clear field %q is configured more than once", binding.path)
		}
		helper.overrides[binding.path] = binding.action
	}
	return helper, nil
}

// Apply executes Clear intents from a normalized mutable leaf mask before Ent Save.
// Present values and repeated/map Replace(empty) intents are left to repository setters.
func (helper *ClearHelper) Apply(
	resource proto.Message,
	mask *fieldmaskpb.FieldMask,
	mutation ClearMutation,
) error {
	if resource == nil || !resource.ProtoReflect().IsValid() {
		return fmt.Errorf("entcrud: clear resource is nil")
	}
	if mask == nil {
		return fmt.Errorf("entcrud: normalized write mask is nil")
	}
	if mutation == nil {
		return fmt.Errorf("entcrud: Ent mutation is nil")
	}

	message := resource.ProtoReflect()
	seen := make(map[string]struct{}, len(mask.GetPaths()))
	for _, path := range mask.GetPaths() {
		if _, duplicate := seen[path]; duplicate {
			continue
		}
		seen[path] = struct{}{}
		if path == "*" {
			return fmt.Errorf("entcrud: normalized write mask still contains wildcard")
		}
		leaf, present, err := clearPathPresence(message, path)
		if err != nil {
			return fmt.Errorf("entcrud: clear path %q: %w", path, err)
		}
		if leaf.IsList() || leaf.IsMap() {
			continue
		}
		if !leaf.HasPresence() {
			return fmt.Errorf("entcrud: clear path %q has no Proto presence", path)
		}
		if present {
			continue
		}
		if action, ok := helper.overrides[path]; ok {
			if err := action(mutation); err != nil {
				return fmt.Errorf("entcrud: clear path %q override: %w", path, err)
			}
			continue
		}
		if strings.Contains(path, ".") {
			return fmt.Errorf("entcrud: clear path %q requires an explicit nested override", path)
		}
		if err := mutation.ClearField(path); err != nil {
			return fmt.Errorf("entcrud: clear path %q as same-name Ent field: %w", path, err)
		}
	}
	return nil
}

func clearPathPresence(message protoreflect.Message, path string) (protoreflect.FieldDescriptor, bool, error) {
	parts := strings.Split(path, ".")
	current := message
	for index, part := range parts {
		field := current.Descriptor().Fields().ByName(protoreflect.Name(part))
		if field == nil {
			return nil, false, fmt.Errorf("field is unknown")
		}
		if index == len(parts)-1 {
			return field, current.Has(field), nil
		}
		if field.IsList() || field.IsMap() || field.Message() == nil {
			return nil, false, fmt.Errorf("intermediate field %q is not a singular message", part)
		}
		if !current.Has(field) {
			return resolveClearLeaf(field.Message(), parts[index+1:])
		}
		current = current.Get(field).Message()
	}
	return nil, false, fmt.Errorf("path is empty")
}

func resolveClearLeaf(
	descriptor protoreflect.MessageDescriptor,
	parts []string,
) (protoreflect.FieldDescriptor, bool, error) {
	for index, part := range parts {
		field := descriptor.Fields().ByName(protoreflect.Name(part))
		if field == nil {
			return nil, false, fmt.Errorf("field is unknown")
		}
		if index == len(parts)-1 {
			return field, false, nil
		}
		if field.IsList() || field.IsMap() || field.Message() == nil {
			return nil, false, fmt.Errorf("intermediate field %q is not a singular message", part)
		}
		descriptor = field.Message()
	}
	return nil, false, fmt.Errorf("path is empty")
}
