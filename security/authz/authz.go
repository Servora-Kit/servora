// Package authz provides engine- and identity-agnostic helpers for resolving
// Servora AuthzRule targets and pre-classifying static RPC authorization rules.
package authz

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	authzpb "github.com/Servora-Kit/servora/api/go/servora/security/authz/v1"
	"go.einride.tech/aip/resourcename"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ErrInvalidTarget indicates that a request payload field is missing, empty,
// uses the AIP wildcard "-" on the checked variable, or fails to match the
// declared AIP resource_name pattern (maps to HTTP 400 / INVALID_ARGUMENT).
var ErrInvalidTarget = errors.New("authz: invalid request resource target")

// TargetTuple identifies one deduplicated static authorization check target
// without caller identity.
type TargetTuple struct {
	Action       string
	ResourceType string
	ResourceID   string
}

// ParseResourceNamePatternVariables validates a relative AIP-122 resource name
// pattern with alternating literal/variable segments and returns its unique
// variable names in declaration order.
func ParseResourceNamePatternVariables(pattern string) ([]string, error) {
	if pattern == "" || strings.HasPrefix(pattern, "/") || strings.HasSuffix(pattern, "/") {
		return nil, fmt.Errorf("must be a non-empty relative path")
	}
	if err := resourcename.ValidatePattern(pattern); err != nil {
		return nil, err
	}
	var variables []string
	var sc resourcename.Scanner
	sc.Init(pattern)
	for index := 0; sc.Scan(); index++ {
		seg := sc.Segment()
		wantVariable := index%2 == 1
		if seg.IsVariable() != wantVariable {
			if !wantVariable {
				return nil, fmt.Errorf("segment %q must be a collection or singleton literal", seg)
			}
			return nil, fmt.Errorf("segment %q must be a variable", seg)
		}
		if seg.IsVariable() {
			variable := string(seg.Literal())
			if slices.Contains(variables, variable) {
				return nil, fmt.Errorf("variable %q is repeated", variable)
			}
			variables = append(variables, variable)
		}
	}
	if len(variables) == 0 {
		return nil, fmt.Errorf("must declare at least one variable")
	}
	return variables, nil
}

// ResolveResourceNameRuleTarget validates and normalizes a ResourceNameTarget
// rule definition, returning (fieldPath, pattern, variable, nil) on success.
func ResolveResourceNameRuleTarget(target *authzpb.ResourceNameTarget) (string, string, string, error) {
	if target == nil {
		return "", "", "", fmt.Errorf("authz: authorization rule resource_name target is missing")
	}
	fieldPath := target.GetField()
	if !validNonBlankTrimmed(fieldPath) {
		return "", "", "", fmt.Errorf("authz: authorization rule resource_name.field is invalid")
	}
	pattern := target.GetPattern()
	if !validNonBlankTrimmed(pattern) {
		return "", "", "", fmt.Errorf("authz: authorization rule resource_name.pattern is invalid")
	}
	variables, err := ParseResourceNamePatternVariables(pattern)
	if err != nil {
		return "", "", "", fmt.Errorf("authz: authorization rule resource_name.pattern %q: %w", pattern, err)
	}
	variable := target.GetVariable()
	if variable != strings.TrimSpace(variable) {
		return "", "", "", fmt.Errorf("authz: authorization rule resource_name.variable is invalid")
	}
	if variable == "" {
		if len(variables) != 1 {
			return "", "", "", fmt.Errorf("authz: authorization rule resource_name.variable is required for pattern %q", pattern)
		}
		variable = variables[0]
	} else if !slices.Contains(variables, variable) {
		return "", "", "", fmt.Errorf("authz: authorization rule resource_name.variable %q not found in pattern %q", variable, pattern)
	}
	return fieldPath, pattern, variable, nil
}

// ResolveTargetResourceID extracts the bare target resource ID for an AuthzRule
// from a static rule configuration, scalar request field, or AIP-122 resource_name field.
// Rule misconfiguration returns a plain error (500); malformed request payloads
// wrap ErrInvalidTarget (400).
func ResolveTargetResourceID(rule *authzpb.AuthzRule, request any) (string, error) {
	if rule == nil {
		return "", fmt.Errorf("authz: authorization rule is nil")
	}
	switch target := rule.GetTarget().(type) {
	case *authzpb.AuthzRule_ResourceId:
		if !validNonBlankTrimmed(target.ResourceId) {
			return "", fmt.Errorf("authz: authorization rule static resource_id is invalid")
		}
		return target.ResourceId, nil
	case *authzpb.AuthzRule_ResourceIdField:
		if !validNonBlankTrimmed(target.ResourceIdField) {
			return "", fmt.Errorf("authz: authorization rule resource_id_field is invalid")
		}
		resolved, err := resourceIDFromRequest(target.ResourceIdField, request)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidTarget, err)
		}
		return resolved, nil
	case *authzpb.AuthzRule_ResourceName:
		fieldPath, pattern, variable, err := ResolveResourceNameRuleTarget(target.ResourceName)
		if err != nil {
			return "", err
		}
		resolved, err := resourceIDFromResourceName(fieldPath, pattern, variable, request)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidTarget, err)
		}
		return resolved, nil
	default:
		return "", fmt.Errorf("authz: authorization rule target is missing")
	}
}

// ClassifyStaticOperations pre-classifies a slice of RPC operation names against rules:
//   - Unconfigured operations or invalid rule definitions -> decided[op] = false
//   - AUTHZ_MODE_NONE or valid dynamic request targets (resource_id_field / resource_name) -> decided[op] = true
//   - Valid static resource_id targets -> deduplicated into pending with pendingIndex[op] -> index in pending
func ClassifyStaticOperations(
	rules map[string]*authzpb.AuthzRule,
	operations []string,
) (decided map[string]bool, pending []TargetTuple, pendingIndex map[string]int) {
	decided = make(map[string]bool, len(operations))
	if len(operations) == 0 {
		return decided, nil, nil
	}

	indexByTuple := make(map[TargetTuple]int)
	pendingIndex = make(map[string]int)

	for _, op := range operations {
		rule := rules[op]
		if rule == nil {
			decided[op] = false
			continue
		}
		switch rule.GetMode() {
		case authzpb.AuthzMode_AUTHZ_MODE_NONE:
			decided[op] = true
		case authzpb.AuthzMode_AUTHZ_MODE_REQUIRED:
			if !validNonBlankTrimmed(rule.GetAction()) || !validNonBlankTrimmed(rule.GetResourceType()) {
				decided[op] = false
				continue
			}
			switch target := rule.GetTarget().(type) {
			case *authzpb.AuthzRule_ResourceIdField:
				decided[op] = validNonBlankTrimmed(target.ResourceIdField)
			case *authzpb.AuthzRule_ResourceName:
				_, _, _, err := ResolveResourceNameRuleTarget(target.ResourceName)
				decided[op] = err == nil
			case *authzpb.AuthzRule_ResourceId:
				if !validNonBlankTrimmed(target.ResourceId) {
					decided[op] = false
					continue
				}
				tuple := TargetTuple{
					Action:       rule.GetAction(),
					ResourceType: rule.GetResourceType(),
					ResourceID:   target.ResourceId,
				}
				idx, exists := indexByTuple[tuple]
				if !exists {
					idx = len(pending)
					indexByTuple[tuple] = idx
					pending = append(pending, tuple)
				}
				pendingIndex[op] = idx
			default:
				decided[op] = false
			}
		default:
			decided[op] = false
		}
	}
	return decided, pending, pendingIndex
}

func validNonBlankTrimmed(s string) bool {
	trimmed := strings.TrimSpace(s)
	return trimmed != "" && s == trimmed
}

func resolveRequestField(fieldPath string, request any) (protoreflect.FieldDescriptor, protoreflect.Value, error) {
	message, ok := request.(proto.Message)
	if !ok {
		return nil, protoreflect.Value{}, fmt.Errorf("request is not a proto message")
	}
	current := message.ProtoReflect()
	if !current.IsValid() {
		return nil, protoreflect.Value{}, fmt.Errorf("request proto message is invalid")
	}
	segments := strings.Split(fieldPath, ".")
	for index, segment := range segments {
		field := current.Descriptor().Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return nil, protoreflect.Value{}, fmt.Errorf("resource field %q is missing", strings.Join(segments[:index+1], "."))
		}
		if oneof := field.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
			return nil, protoreflect.Value{}, fmt.Errorf("resource field %q belongs to a oneof", strings.Join(segments[:index+1], "."))
		}
		if index < len(segments)-1 {
			if (field.Kind() != protoreflect.MessageKind && field.Kind() != protoreflect.GroupKind) || field.IsList() || field.IsMap() || !current.Has(field) {
				return nil, protoreflect.Value{}, fmt.Errorf("resource field %q is unavailable", strings.Join(segments[:index+1], "."))
			}
			current = current.Get(field).Message()
			continue
		}
		if field.IsList() || field.IsMap() {
			return nil, protoreflect.Value{}, fmt.Errorf("resource field %q is not singular", fieldPath)
		}
		if field.HasPresence() && !current.Has(field) {
			return nil, protoreflect.Value{}, fmt.Errorf("resource field %q is unavailable", fieldPath)
		}
		return field, current.Get(field), nil
	}
	return nil, protoreflect.Value{}, fmt.Errorf("resource field path is empty")
}

func resourceIDFromRequest(fieldPath string, request any) (string, error) {
	field, value, err := resolveRequestField(fieldPath, request)
	if err != nil {
		return "", err
	}
	var resourceID string
	switch field.Kind() {
	case protoreflect.StringKind:
		resourceID = value.String()
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		resourceID = strconv.FormatInt(value.Int(), 10)
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		resourceID = strconv.FormatUint(value.Uint(), 10)
	default:
		return "", fmt.Errorf("resource field %q has unsupported kind %s", fieldPath, field.Kind())
	}
	if strings.TrimSpace(resourceID) == "" {
		return "", fmt.Errorf("resource field %q is empty", fieldPath)
	}
	return resourceID, nil
}

func resourceIDFromResourceName(fieldPath, pattern, variable string, request any) (string, error) {
	field, value, err := resolveRequestField(fieldPath, request)
	if err != nil {
		return "", err
	}
	if field.Kind() != protoreflect.StringKind {
		return "", fmt.Errorf("resource_name field %q has unsupported kind %s", fieldPath, field.Kind())
	}
	rawName := value.String()
	if rawName == "" || strings.HasPrefix(rawName, "/") || strings.HasSuffix(rawName, "/") || !resourcename.Match(pattern, rawName) {
		return "", fmt.Errorf("resource_name %q does not match pattern %q", rawName, pattern)
	}

	var patScanner, valScanner resourcename.Scanner
	patScanner.Init(pattern)
	valScanner.Init(rawName)
	var extracted string
	for patScanner.Scan() && valScanner.Scan() {
		valSeg := valScanner.Segment()
		if strings.TrimSpace(string(valSeg)) == "" {
			return "", fmt.Errorf("resource_name %q contains blank segment", rawName)
		}
		if patSeg := patScanner.Segment(); patSeg.IsVariable() && string(patSeg.Literal()) == variable {
			extracted = string(valSeg)
		}
	}
	if extracted == "" || extracted == resourcename.Wildcard {
		return "", fmt.Errorf("resource_name %q variable %q must not be wildcard %q", rawName, variable, resourcename.Wildcard)
	}
	return extracted, nil
}
