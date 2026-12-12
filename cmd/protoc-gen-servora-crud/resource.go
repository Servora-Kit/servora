package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"go.einride.tech/aip/reflect/aipreflect"
	"go.einride.tech/aip/resourcename"
	annotations "google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type parentAccessor struct {
	methodName string
	returnType string
	variables  []string
}

type resourceInfo struct {
	file       *protogen.File
	typeName   string
	label      string
	sortKey    string
	message    *protogen.Message
	descriptor *annotations.ResourceDescriptor
	patterns   []namePattern
	variables  []string
	singleton  bool
	fields     []resourceField
	writable   []resourceField
	parents    []parentAccessor
}

func (r *resourceInfo) nameOnly() bool {
	return r.message == nil
}

type resourceField struct {
	path     string
	symbol   string
	field    *protogen.Field
	writable bool
}

type namePattern struct {
	raw               string
	segments          []nameSegment
	variables         []string
	constructorSuffix string
	parentSkeleton    string
	topLevel          bool
	singleton         bool
}

type nameSegment struct {
	literal  string
	variable string
}

var reservedNameHelperMethods = map[string]struct{}{
	"Validate":         {},
	"String":           {},
	"Format":           {},
	"MustFormat":       {},
	"ContainsWildcard": {},
	"Type":             {},
	"Pattern":          {},
	"MarshalText":      {},
	"UnmarshalText":    {},
}

func discoverResources(file *protogen.File) ([]*resourceInfo, error) {
	var resources []*resourceInfo
	seenInFile := make(map[string]string)
	register := func(info *resourceInfo) error {
		if prev, exists := seenInFile[info.typeName]; exists {
			return fmt.Errorf("crud: conflicting generated resource symbol %q between %s and %s", info.typeName, prev, info.label)
		}
		seenInFile[info.typeName] = info.label
		resources = append(resources, info)
		return nil
	}

	for _, def := range fileResourceDefinitions(file.Desc) {
		info, err := buildResourceDefinitionInfo(file, def)
		if err != nil {
			return nil, err
		}
		if err := register(info); err != nil {
			return nil, err
		}
	}

	var visit func(messages []*protogen.Message) error
	visit = func(messages []*protogen.Message) error {
		for _, message := range messages {
			if resource, present := resourceDescriptor(message.Desc); present {
				info, err := buildMessageResourceInfo(file, message, resource)
				if err != nil {
					return err
				}
				if err := register(info); err != nil {
					return err
				}
			}
			if err := visit(message.Messages); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(file.Messages); err != nil {
		return nil, err
	}

	sort.Slice(resources, func(left, right int) bool {
		return resources[left].sortKey < resources[right].sortKey
	})
	return resources, nil
}

func buildResourceDefinitionInfo(
	file *protogen.File,
	descriptor *annotations.ResourceDescriptor,
) (*resourceInfo, error) {
	rawType := strings.TrimSpace(descriptor.GetType())
	if rawType == "" {
		return nil, fmt.Errorf("crud: file %s: google.api.resource_definition type is empty", file.Desc.Path())
	}
	resType := aipreflect.ResourceType(rawType)
	if err := resType.Validate(); err != nil {
		return nil, fmt.Errorf("crud: file %s resource_definition %q: %w", file.Desc.Path(), rawType, err)
	}
	typeName := resType.Type()
	label := fmt.Sprintf("%s (%s)", rawType, file.Desc.Path())
	patterns, variables, singleton, err := compileResourcePatterns(label, descriptor.GetPattern())
	if err != nil {
		return nil, err
	}
	return &resourceInfo{
		file:       file,
		typeName:   typeName,
		label:      label,
		sortKey:    "0:" + rawType,
		descriptor: descriptor,
		patterns:   patterns,
		variables:  variables,
		singleton:  singleton,
	}, nil
}

func buildMessageResourceInfo(
	file *protogen.File,
	message *protogen.Message,
	descriptor *annotations.ResourceDescriptor,
) (*resourceInfo, error) {
	fullName := string(message.Desc.FullName())
	rawType := strings.TrimSpace(descriptor.GetType())
	if rawType == "" {
		return nil, fmt.Errorf("crud: resource %s: google.api.resource type is empty", fullName)
	}
	if err := aipreflect.ResourceType(rawType).Validate(); err != nil {
		return nil, fmt.Errorf("crud: resource %s: %w", fullName, err)
	}
	var identifier *protogen.Field
	for _, field := range message.Fields {
		if !hasBehavior(field.Desc, annotations.FieldBehavior_IDENTIFIER) {
			continue
		}
		if identifier != nil {
			return nil, fmt.Errorf("crud: resource %s: multiple IDENTIFIER fields (%s and %s)", fullName, identifier.Desc.Name(), field.Desc.Name())
		}
		identifier = field
	}
	if identifier == nil {
		return nil, fmt.Errorf("crud: resource %s: missing IDENTIFIER field name", fullName)
	}
	if identifier.Desc.Name() != "name" || identifier.Desc.Kind() != protoreflect.StringKind || identifier.Desc.IsList() || identifier.Desc.IsMap() {
		return nil, fmt.Errorf("crud: resource %s: IDENTIFIER must be singular string field name", fullName)
	}

	patterns, variables, singleton, err := compileResourcePatterns(fullName, descriptor.GetPattern())
	if err != nil {
		return nil, err
	}

	fields, err := collectResourceFields(message)
	if err != nil {
		return nil, fmt.Errorf("crud: resource %s: %w", fullName, err)
	}
	writable := make([]resourceField, 0, len(fields))
	for _, field := range fields {
		if field.writable {
			writable = append(writable, field)
		}
	}
	return &resourceInfo{
		file:       file,
		typeName:   message.GoIdent.GoName,
		label:      fullName,
		sortKey:    "1:" + fullName,
		message:    message,
		descriptor: descriptor,
		patterns:   patterns,
		variables:  variables,
		singleton:  singleton,
		fields:     fields,
		writable:   writable,
	}, nil
}

func compileResourcePatterns(label string, rawPatterns []string) ([]namePattern, []string, bool, error) {
	if len(rawPatterns) == 0 {
		return nil, nil, false, fmt.Errorf("crud: resource %s: google.api.resource pattern is empty", label)
	}
	patterns := make([]namePattern, len(rawPatterns))
	skeletons := make(map[string]string, len(patterns))
	variableSet := make(map[string]struct{})
	goVariables := make(map[string]struct {
		variable string
		pattern  string
	})
	var variables []string
	for index, raw := range rawPatterns {
		pattern, err := parseNamePattern(raw)
		if err != nil {
			return nil, nil, false, fmt.Errorf("crud: resource %s pattern %q: %w", label, raw, err)
		}
		if index > 0 && pattern.singleton != patterns[0].singleton {
			return nil, nil, false, fmt.Errorf(
				"crud: resource %s cannot mix singleton and collection patterns (%q and %q)",
				label, rawPatterns[0], raw,
			)
		}
		skeleton := patternSkeleton(pattern)
		if previous, duplicate := skeletons[skeleton]; duplicate {
			return nil, nil, false, fmt.Errorf("crud: resource %s patterns %q and %q have ambiguous skeleton %q", label, previous, raw, skeleton)
		}
		skeletons[skeleton] = raw
		patterns[index] = pattern
		for _, variable := range pattern.variables {
			goName := goExportedName(variable)
			if previous, collision := goVariables[goName]; collision && previous.variable != variable {
				return nil, nil, false, fmt.Errorf(
					"crud: resource %s patterns %q and %q use variables %q and %q both generate Go identifier %q",
					label, previous.pattern, raw, previous.variable, variable, goName,
				)
			}
			goVariables[goName] = struct {
				variable string
				pattern  string
			}{variable: variable, pattern: raw}
			if _, seen := variableSet[variable]; seen {
				continue
			}
			variableSet[variable] = struct{}{}
			variables = append(variables, variable)
		}
	}
	return patterns, variables, patterns[0].singleton, nil
}

func resolveParentAccessors(targets []*resourceInfo, pool []*resourceInfo) {
	type patternOwner struct {
		resource  *resourceInfo
		ambiguous bool
	}
	byPkgAndPattern := make(map[string]patternOwner, len(pool))
	for _, candidate := range pool {
		if len(candidate.patterns) != 1 {
			continue
		}
		key := string(candidate.file.GoImportPath) + "\x00" + candidate.patterns[0].raw
		if existing, exists := byPkgAndPattern[key]; exists {
			if existing.resource.typeName != candidate.typeName {
				byPkgAndPattern[key] = patternOwner{ambiguous: true}
			}
			continue
		}
		byPkgAndPattern[key] = patternOwner{resource: candidate}
	}

	for _, target := range targets {
		if len(target.patterns) != 1 {
			continue
		}
		fieldNames := make(map[string]struct{}, len(target.variables))
		for _, v := range target.variables {
			fieldNames[goExportedName(v)] = struct{}{}
		}
		selfNameType := target.typeName + "Name"
		resourcename.RangeParents(target.patterns[0].raw, func(parentPattern string) bool {
			key := string(target.file.GoImportPath) + "\x00" + parentPattern
			owner, ok := byPkgAndPattern[key]
			if !ok || owner.ambiguous || owner.resource.typeName == target.typeName {
				return true
			}
			methodName := owner.resource.typeName + "Name"
			if methodName == selfNameType {
				return true
			}
			if _, reserved := reservedNameHelperMethods[methodName]; reserved {
				return true
			}
			if _, collidesField := fieldNames[methodName]; collidesField {
				return true
			}
			target.parents = append(target.parents, parentAccessor{
				methodName: methodName,
				returnType: methodName,
				variables:  slices.Clone(owner.resource.patterns[0].variables),
			})
			return true
		})
	}
}

func fileResourceDefinitions(file protoreflect.FileDescriptor) []*annotations.ResourceDescriptor {
	options := file.Options()
	if options == nil || !proto.HasExtension(options, annotations.E_ResourceDefinition) {
		return nil
	}
	defs, _ := proto.GetExtension(options, annotations.E_ResourceDefinition).([]*annotations.ResourceDescriptor)
	var out []*annotations.ResourceDescriptor
	for _, def := range defs {
		if def != nil {
			out = append(out, def)
		}
	}
	return out
}

func resourceDescriptor(message protoreflect.MessageDescriptor) (*annotations.ResourceDescriptor, bool) {
	options := message.Options()
	if options == nil || !proto.HasExtension(options, annotations.E_Resource) {
		return nil, false
	}
	resource, ok := proto.GetExtension(options, annotations.E_Resource).(*annotations.ResourceDescriptor)
	return resource, ok && resource != nil
}

func parseNamePattern(raw string) (namePattern, error) {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return namePattern{}, fmt.Errorf("must be a non-empty relative path")
	}
	if err := resourcename.ValidatePattern(raw); err != nil {
		return namePattern{}, err
	}

	pattern := namePattern{raw: raw}
	seenVariables := make(map[string]struct{})
	var fixed []string
	var sc resourcename.Scanner
	sc.Init(raw)
	for index := 0; sc.Scan(); index++ {
		seg := sc.Segment()
		wantVariable := index%2 == 1
		if seg.IsVariable() != wantVariable {
			if !wantVariable {
				return namePattern{}, fmt.Errorf("segment %q must be a collection or singleton literal", seg)
			}
			return namePattern{}, fmt.Errorf("segment %q must be a variable following collection %q", seg, pattern.segments[index-1].literal)
		}
		if seg.IsVariable() {
			variable := string(seg.Literal())
			if _, duplicate := seenVariables[variable]; duplicate {
				return namePattern{}, fmt.Errorf("variable %q is repeated", variable)
			}
			seenVariables[variable] = struct{}{}
			pattern.segments = append(pattern.segments, nameSegment{variable: variable})
			pattern.variables = append(pattern.variables, variable)
		} else {
			lit := string(seg.Literal())
			pattern.segments = append(pattern.segments, nameSegment{literal: lit})
			fixed = append(fixed, lit)
		}
	}

	pattern.singleton = len(pattern.segments)%2 == 1
	if pattern.singleton {
		pattern.topLevel = len(pattern.segments) == 1
		pattern.parentSkeleton = patternSkeleton(namePattern{segments: pattern.segments[:len(pattern.segments)-1]})
	} else {
		pattern.topLevel = len(pattern.segments) == 2
		pattern.parentSkeleton = patternSkeleton(namePattern{segments: pattern.segments[:len(pattern.segments)-2]})
	}

	var suffix strings.Builder
	for _, part := range fixed {
		suffix.WriteString(goExportedName(part))
	}
	pattern.constructorSuffix = suffix.String()
	return pattern, nil
}

func patternSkeleton(pattern namePattern) string {
	parts := make([]string, len(pattern.segments))
	for index, segment := range pattern.segments {
		if segment.variable != "" {
			parts[index] = "{}"
		} else {
			parts[index] = segment.literal
		}
	}
	return strings.Join(parts, "/")
}

func collectResourceFields(message *protogen.Message) ([]resourceField, error) {
	var fields []resourceField
	bySymbol := make(map[string]string)
	err := walkMessageFields(message, func(walked walkedField) (bool, error) {
		if previous, exists := bySymbol[walked.Symbol]; exists {
			return false, fmt.Errorf("generated field symbol %s collides for %s and %s", walked.Symbol, previous, walked.Path)
		}
		bySymbol[walked.Symbol] = walked.Path
		fields = append(fields, resourceField{
			path:     walked.Path,
			symbol:   walked.Symbol,
			field:    walked.Field,
			writable: isWritableWalkedField(walked),
		})
		return true, nil
	})
	return fields, err
}

func hasBehavior(field protoreflect.FieldDescriptor, wanted annotations.FieldBehavior) bool {
	behaviors, _ := proto.GetExtension(field.Options(), annotations.E_FieldBehavior).([]annotations.FieldBehavior)
	return slices.Contains(behaviors, wanted)
}

func isWritableWalkedField(walked walkedField) bool {
	if !isWritableResourceField(walked.Field.Desc) {
		return false
	}
	for _, ancestor := range walked.Ancestors {
		if !isWritableResourceField(ancestor.Desc) {
			return false
		}
	}
	return true
}

func isWritableResourceField(field protoreflect.FieldDescriptor) bool {
	return !hasBehavior(field, annotations.FieldBehavior_IDENTIFIER) &&
		!hasBehavior(field, annotations.FieldBehavior_OUTPUT_ONLY) &&
		!hasBehavior(field, annotations.FieldBehavior_IMMUTABLE) &&
		field.Name() != "etag"
}

func goExportedName(value string) string {
	parts := strings.FieldsFunc(value, func(character rune) bool { return character == '_' || character == '-' || character == '.' })
	var result strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		runes := []rune(part)
		runes[0] = unicode.ToUpper(runes[0])
		result.WriteString(string(runes))
	}
	return result.String()
}
