// Command protoc-gen-servora-authz translates Servora AuthZ annotations into
// authz_rules.gen.go files consumed by RPC authorization middlewares.
package main

import (
	"fmt"
	"path"
	"slices"
	"strings"

	authzpb "github.com/Servora-Kit/servora/api/go/servora/security/authz/v1"
	"github.com/Servora-Kit/servora/codegen/ruleplan"
	"github.com/Servora-Kit/servora/security/authz"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/pluginpb"
)

func main() {
	protogen.Options{}.Run(func(gen *protogen.Plugin) error {
		gen.SupportedFeatures = uint64(pluginpb.CodeGeneratorResponse_FEATURE_PROTO3_OPTIONAL)
		return generate(gen)
	})
}

func generate(gen *protogen.Plugin) error {
	groups, err := ruleplan.Build(gen, ruleplan.Config[*authzpb.AuthzRule]{
		MethodExtension:  authzpb.E_Rule,
		ServiceExtension: authzpb.E_ServiceDefault,
		ValidateDeclared: validateDeclaredRule,
		AcceptMerged: func(context ruleplan.MethodContext, rule *authzpb.AuthzRule) (bool, error) {
			if err := validateCheckRule(context.Operation, rule, context.Method.Input.Desc); err != nil {
				return false, err
			}
			return true, nil
		},
	})
	if err != nil {
		return err
	}
	for _, group := range groups {
		file := group.TargetFile
		generated := gen.NewGeneratedFile(
			path.Join(group.Directory, "authz_rules.gen.go"),
			file.GoImportPath,
		)
		generateFile(generated, file.GoPackageName, group.Entries)
	}
	return nil
}

func validateDeclaredRule(context ruleplan.DeclarationContext, rule *authzpb.AuthzRule) error {
	if rule == nil {
		return nil
	}
	switch rule.GetMode() {
	case authzpb.AuthzMode_AUTHZ_MODE_UNSPECIFIED,
		authzpb.AuthzMode_AUTHZ_MODE_NONE,
		authzpb.AuthzMode_AUTHZ_MODE_REQUIRED:
		return nil
	default:
		method := "<service_default>"
		if context.Method != nil {
			method = string(context.Method.Desc.Name())
		}
		return fmt.Errorf(
			"authz: %s service %s method %s: unknown AuthzMode %d",
			context.File.Desc.Path(), context.Service.Desc.FullName(), method, rule.GetMode(),
		)
	}
}

func validateCheckRule(operation string, rule *authzpb.AuthzRule, input protoreflect.MessageDescriptor) error {
	if rule.GetMode() != authzpb.AuthzMode_AUTHZ_MODE_REQUIRED {
		return nil
	}
	action := rule.GetAction()
	if strings.TrimSpace(action) == "" {
		return fmt.Errorf("authz: operation %q REQUIRED rule requires action", operation)
	}
	if action != strings.TrimSpace(action) {
		return fmt.Errorf("authz: operation %q action must not contain leading or trailing whitespace", operation)
	}
	resourceType := rule.GetResourceType()
	if strings.TrimSpace(resourceType) == "" {
		return fmt.Errorf("authz: operation %q REQUIRED rule requires resource_type", operation)
	}
	if resourceType != strings.TrimSpace(resourceType) {
		return fmt.Errorf("authz: operation %q resource_type must not contain leading or trailing whitespace", operation)
	}
	switch target := rule.GetTarget().(type) {
	case *authzpb.AuthzRule_ResourceId:
		if target.ResourceId == "" {
			return fmt.Errorf("authz: operation %q REQUIRED rule requires exactly one non-empty resource target", operation)
		}
		if target.ResourceId != strings.TrimSpace(target.ResourceId) {
			return fmt.Errorf("authz: operation %q resource_id must not contain leading or trailing whitespace", operation)
		}
		return nil
	case *authzpb.AuthzRule_ResourceIdField:
		if target.ResourceIdField == "" {
			return fmt.Errorf("authz: operation %q REQUIRED rule requires exactly one non-empty resource target", operation)
		}
		return validateRequestFieldPath(operation, "resource_id_field", target.ResourceIdField, input, validResourceIDKind)
	case *authzpb.AuthzRule_ResourceName:
		if target.ResourceName == nil {
			return fmt.Errorf("authz: operation %q REQUIRED rule requires exactly one non-empty resource target", operation)
		}
		return validateAndNormalizeResourceNameTarget(operation, target.ResourceName, input)
	default:
		return fmt.Errorf("authz: operation %q REQUIRED rule requires exactly one non-empty resource target", operation)
	}
}

func validateRequestFieldPath(
	operation string,
	attrName string,
	fieldPath string,
	input protoreflect.MessageDescriptor,
	acceptKind func(protoreflect.Kind) bool,
) error {
	if fieldPath != strings.TrimSpace(fieldPath) {
		return fmt.Errorf("authz: operation %q %s must not contain leading or trailing whitespace", operation, attrName)
	}
	current := input
	segments := strings.Split(fieldPath, ".")
	for index, segment := range segments {
		if segment == "" {
			return fmt.Errorf("authz: operation %q %s %q contains an empty segment", operation, attrName, fieldPath)
		}
		field := current.Fields().ByName(protoreflect.Name(segment))
		if field == nil {
			return fmt.Errorf("authz: operation %q %s %q: field %q not found in %s", operation, attrName, fieldPath, segment, current.FullName())
		}
		if field.IsList() || field.IsMap() {
			return fmt.Errorf("authz: operation %q %s %q: field %q is repeated or map", operation, attrName, fieldPath, segment)
		}
		if oneof := field.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
			return fmt.Errorf("authz: operation %q %s %q: field %q belongs to oneof %q", operation, attrName, fieldPath, segment, oneof.Name())
		}

		if index < len(segments)-1 {
			if field.Kind() != protoreflect.MessageKind && field.Kind() != protoreflect.GroupKind {
				return fmt.Errorf("authz: operation %q %s %q: intermediate field %q is not a message", operation, attrName, fieldPath, segment)
			}
			current = field.Message()
			continue
		}
		if !acceptKind(field.Kind()) {
			return fmt.Errorf("authz: operation %q %s %q has unsupported terminal kind %s", operation, attrName, fieldPath, field.Kind())
		}
	}
	return nil
}

func validateAndNormalizeResourceNameTarget(
	operation string,
	target *authzpb.ResourceNameTarget,
	input protoreflect.MessageDescriptor,
) error {
	fieldPath := target.GetField()
	if strings.TrimSpace(fieldPath) == "" {
		return fmt.Errorf("authz: operation %q resource_name.field is required", operation)
	}
	if err := validateRequestFieldPath(operation, "resource_name.field", fieldPath, input, func(kind protoreflect.Kind) bool {
		return kind == protoreflect.StringKind
	}); err != nil {
		return err
	}

	pattern := target.GetPattern()
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("authz: operation %q resource_name.pattern is required", operation)
	}
	if pattern != strings.TrimSpace(pattern) {
		return fmt.Errorf("authz: operation %q resource_name.pattern must not contain leading or trailing whitespace", operation)
	}
	variables, err := authz.ParseResourceNamePatternVariables(pattern)
	if err != nil {
		return fmt.Errorf("authz: operation %q invalid resource_name.pattern %q: %w", operation, pattern, err)
	}

	variable := target.GetVariable()
	if variable != strings.TrimSpace(variable) {
		return fmt.Errorf("authz: operation %q resource_name.variable must not contain leading or trailing whitespace", operation)
	}
	if variable == "" {
		if len(variables) != 1 {
			return fmt.Errorf("authz: operation %q resource_name.variable is required when pattern %q has multiple variables", operation, pattern)
		}
		target.Variable = variables[0]
		return nil
	}
	if !slices.Contains(variables, variable) {
		return fmt.Errorf("authz: operation %q resource_name.variable %q not found in pattern %q", operation, variable, pattern)
	}
	return nil
}

func validResourceIDKind(kind protoreflect.Kind) bool {
	switch kind {
	case protoreflect.StringKind,
		protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind,
		protoreflect.Uint32Kind, protoreflect.Fixed32Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return true
	default:
		return false
	}
}

func generateFile(g *protogen.GeneratedFile, packageName protogen.GoPackageName, rules []ruleplan.Entry[*authzpb.AuthzRule]) {
	authzPackage := protogen.GoImportPath("github.com/Servora-Kit/servora/api/go/servora/security/authz/v1")
	protoPackage := protogen.GoImportPath("google.golang.org/protobuf/proto")

	g.P("// Code generated by protoc-gen-servora-authz. DO NOT EDIT.")
	g.P()
	g.P("package ", packageName)
	g.P()

	authzRule := g.QualifiedGoIdent(protogen.GoIdent{GoName: "AuthzRule", GoImportPath: authzPackage})
	protoClone := g.QualifiedGoIdent(protogen.GoIdent{GoName: "Clone", GoImportPath: protoPackage})
	resourceID := g.QualifiedGoIdent(protogen.GoIdent{GoName: "AuthzRule_ResourceId", GoImportPath: authzPackage})
	resourceIDField := g.QualifiedGoIdent(protogen.GoIdent{GoName: "AuthzRule_ResourceIdField", GoImportPath: authzPackage})
	resourceName := g.QualifiedGoIdent(protogen.GoIdent{GoName: "AuthzRule_ResourceName", GoImportPath: authzPackage})
	resourceNameTarget := g.QualifiedGoIdent(protogen.GoIdent{GoName: "ResourceNameTarget", GoImportPath: authzPackage})

	g.P("// _authzRules is the immutable backing store for AuthzRules.")
	g.P("var _authzRules = map[string]*", authzRule, "{")
	for _, entry := range rules {
		rule := entry.Rule
		modeIdent := g.QualifiedGoIdent(protogen.GoIdent{
			GoName:       "AuthzMode_" + rule.GetMode().String(),
			GoImportPath: authzPackage,
		})
		g.P(fmt.Sprintf("\t%q: {", entry.Operation))
		g.P("\t\tMode: ", modeIdent, ",")
		if rule.GetAction() != "" {
			g.P(fmt.Sprintf("\t\tAction: %q,", rule.GetAction()))
		}
		if rule.GetResourceType() != "" {
			g.P(fmt.Sprintf("\t\tResourceType: %q,", rule.GetResourceType()))
		}
		switch target := rule.GetTarget().(type) {
		case *authzpb.AuthzRule_ResourceId:
			if target.ResourceId != "" {
				g.P(fmt.Sprintf("\t\tTarget: &%s{ResourceId: %q},", resourceID, target.ResourceId))
			}
		case *authzpb.AuthzRule_ResourceIdField:
			if target.ResourceIdField != "" {
				g.P(fmt.Sprintf("\t\tTarget: &%s{ResourceIdField: %q},", resourceIDField, target.ResourceIdField))
			}
		case *authzpb.AuthzRule_ResourceName:
			if rn := target.ResourceName; rn != nil && (rn.GetField() != "" || rn.GetPattern() != "" || rn.GetVariable() != "") {
				g.P(fmt.Sprintf(
					"\t\tTarget: &%s{ResourceName: &%s{Field: %q, Pattern: %q, Variable: %q}},",
					resourceName,
					resourceNameTarget,
					rn.GetField(),
					rn.GetPattern(),
					rn.GetVariable(),
				))
			}
		}
		g.P("\t},")
	}
	g.P("}")
	g.P()
	g.P("// AuthzRules returns a copy of the authorization rules for this package.")
	g.P("// Each call returns a fresh map and cloned rule messages.")
	g.P("func AuthzRules() map[string]*", authzRule, " {")
	g.P("\tm := make(map[string]*", authzRule, ", len(_authzRules))")
	g.P("\tfor k, v := range _authzRules {")
	g.P("\t\tm[k] = ", protoClone, "(v).(*", authzRule, ")")
	g.P("\t}")
	g.P("\treturn m")
	g.P("}")
}
