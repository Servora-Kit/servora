package proto

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/workspacewrite"
)

// AddServerOptions configures AST-safe RPC method stub generation from a .proto file.
type AddServerOptions struct {
	RootDir   string
	ProtoPath string
	Service   string
	TargetDir string
	DryRun    bool
}

// AddServerResult summarizes generated or incrementally appended service stub files.
type AddServerResult struct {
	ProtoPath    string                     `json:"proto_path" yaml:"proto_path"`
	TargetDir    string                     `json:"target_dir" yaml:"target_dir"`
	AddedMethods []string                   `json:"added_methods" yaml:"added_methods"`
	DryRun       bool                       `json:"dry_run" yaml:"dry_run"`
	Operations   []workspacewrite.OpSummary `json:"operations" yaml:"operations"`
	Plan         workspacewrite.Plan        `json:"-" yaml:"-"`
}

// ResolveServerTargetDir resolves the destination internal/service directory (returns empty target if ambiguous in micro).
func ResolveServerTargetDir(rootDir, protoRelPath, explicitService, explicitTarget string) (string, bool, error) {
	if strings.TrimSpace(explicitTarget) != "" {
		return filepath.ToSlash(filepath.Clean(explicitTarget)), true, nil
	}
	services, layout, err := project.DiscoverServices(rootDir)
	if err != nil {
		return "", false, err
	}
	if layout == project.LayoutMonolith {
		return "internal/service", true, nil
	}

	if svcName := strings.TrimSpace(explicitService); svcName != "" {
		for _, svc := range services {
			if svc.Name == svcName {
				return svc.RelDir + "/internal/service", true, nil
			}
		}
		return "", false, output.NotFoundError(fmt.Sprintf("service %q not found under app/", svcName))
	}

	// Infer from proto/app/<svc>/...
	norm := filepath.ToSlash(strings.TrimPrefix(filepath.Clean(protoRelPath), "./"))
	if rest, ok := strings.CutPrefix(norm, "proto/app/"); ok {
		if idx := strings.IndexByte(rest, '/'); idx > 0 {
			candidate := rest[:idx]
			for _, svc := range services {
				if svc.Name == candidate {
					return svc.RelDir + "/internal/service", true, nil
				}
			}
		}
	}
	if len(services) == 1 {
		return services[0].RelDir + "/internal/service", true, nil
	}
	return "", false, nil
}

// BuildAddServerPlan parses the .proto file and builds an atomic Plan creating or AST-appending missing RPC stubs.
func BuildAddServerPlan(opts AddServerOptions) (*AddServerResult, error) {
	info, err := ParseProtoFile(opts.RootDir, opts.ProtoPath)
	if err != nil {
		return nil, err
	}
	if len(info.Services) == 0 {
		return nil, output.PreconditionError(fmt.Sprintf("no service declaration found in %s", info.RelPath))
	}
	if info.GoPackagePath == "" {
		return nil, output.PreconditionError(fmt.Sprintf("option go_package is missing in %s", info.RelPath))
	}

	targetRelDir, resolved, err := ResolveServerTargetDir(opts.RootDir, info.RelPath, opts.Service, opts.TargetDir)
	if err != nil {
		return nil, err
	}
	if !resolved {
		return nil, output.UsageMissingFlags(
			[]string{"--service"},
			fmt.Sprintf("sva add server %s --service <service-name>", info.RelPath),
			"cannot infer target microservice from proto path in non-interactive mode",
		)
	}

	plan := workspacewrite.Plan{RootDir: opts.RootDir}
	var addedMethods []string

	for _, svc := range info.Services {
		fileBase := toSnakeCase(strings.TrimSuffix(svc.Name, "Service"))
		if fileBase == "" {
			fileBase = toSnakeCase(svc.Name)
		}
		relGoFile := filepath.ToSlash(filepath.Join(targetRelDir, fileBase+".go"))
		absGoFile := filepath.Join(opts.RootDir, filepath.FromSlash(relGoFile))

		structName := svc.Name
		if !strings.HasSuffix(structName, "Service") {
			structName += "Service"
		}

		pbAlias := info.GoPackageName
		if pbAlias == "" {
			pbAlias = "pb"
		}

		existingRaw, readErr := os.ReadFile(absGoFile)
		if os.IsNotExist(readErr) {
			content, methods, gErr := generateNewServiceFile(structName, svc, info.GoPackagePath, pbAlias)
			if gErr != nil {
				return nil, gErr
			}
			addedMethods = append(addedMethods, methods...)
			plan.Ops = append(plan.Ops, workspacewrite.Op{
				Path:    relGoFile,
				Kind:    workspacewrite.OpCreate,
				Content: content,
				Mode:    0o644,
			})
			continue
		}
		if readErr != nil {
			return nil, output.InternalError(fmt.Sprintf("read existing service file %s", relGoFile), readErr)
		}

		updated, methods, mErr := appendMissingMethods(relGoFile, existingRaw, structName, svc, info.GoPackagePath, pbAlias)
		if mErr != nil {
			return nil, mErr
		}
		if len(methods) > 0 {
			addedMethods = append(addedMethods, methods...)
			plan.Ops = append(plan.Ops, workspacewrite.Op{
				Path:           relGoFile,
				Kind:           workspacewrite.OpUpdate,
				Content:        updated,
				ExpectedSHA256: workspacewrite.SHA256Hex(existingRaw),
			})
		}
	}

	return &AddServerResult{
		ProtoPath:    info.RelPath,
		TargetDir:    targetRelDir,
		AddedMethods: addedMethods,
		DryRun:       opts.DryRun,
		Operations:   plan.Summaries(),
		Plan:         plan,
	}, nil
}

// ApplyAddServerPlan commits planned service file creations/appends atomically.
func ApplyAddServerPlan(res *AddServerResult) error {
	if res.DryRun || len(res.Plan.Ops) == 0 {
		return nil
	}
	return workspacewrite.Apply(res.Plan)
}

func generateNewServiceFile(structName string, svc ServiceDef, goPkgPath, pbAlias string) ([]byte, []string, error) {
	needContext := false
	needEmptyPB := false
	for _, m := range svc.Methods {
		if !m.ClientStreaming && !m.ServerStreaming {
			needContext = true
		}
		if isEmptyType(m.RequestType) || isEmptyType(m.ResponseType) {
			needEmptyPB = true
		}
	}

	var b bytes.Buffer
	b.WriteString("package service\n\nimport (\n")
	if needContext {
		b.WriteString("\t\"context\"\n")
	}
	fmt.Fprintf(&b, "\n\t%s %q\n", pbAlias, goPkgPath)
	b.WriteString("\t\"google.golang.org/grpc/codes\"\n")
	b.WriteString("\t\"google.golang.org/grpc/status\"\n")
	if needEmptyPB {
		b.WriteString("\t\"google.golang.org/protobuf/types/known/emptypb\"\n")
	}
	b.WriteString(")\n\n")
	fmt.Fprintf(&b, "// %s implements %s.%sServer.\n", structName, pbAlias, svc.Name)
	fmt.Fprintf(&b, "type %s struct {\n\t%s.Unimplemented%sServer\n}\n\n", structName, pbAlias, svc.Name)
	fmt.Fprintf(&b, "// New%s constructs %s.\n", structName, structName)
	fmt.Fprintf(&b, "func New%s() *%s {\n\treturn &%s{}\n}\n", structName, structName, structName)

	added := make([]string, 0, len(svc.Methods))
	for _, m := range svc.Methods {
		b.WriteString("\n")
		b.WriteString(renderMethodStub(structName, svc.Name, pbAlias, m))
		added = append(added, svc.Name+"."+m.Name)
	}

	formatted, err := format.Source(b.Bytes())
	if err != nil {
		return nil, nil, output.InternalError("format generated service file", err)
	}
	return formatted, added, nil
}

func appendMissingMethods(filePath string, existing []byte, structName string, svc ServiceDef, goPkgPath, defaultAlias string) ([]byte, []string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, existing, parser.ParseComments)
	if err != nil {
		return nil, nil, output.PreconditionError(fmt.Sprintf("parse existing Go file %s: %v", filePath, err))
	}

	pbAlias := defaultAlias
	hasPBImport := false
	hasContext := false
	hasCodes := false
	hasStatus := false
	hasEmptyPB := false

	for _, imp := range file.Imports {
		pathVal := strings.Trim(imp.Path.Value, `"`)
		switch pathVal {
		case goPkgPath:
			hasPBImport = true
			if imp.Name != nil && imp.Name.Name != "" {
				pbAlias = imp.Name.Name
			}
		case "context":
			hasContext = true
		case "google.golang.org/grpc/codes":
			hasCodes = true
		case "google.golang.org/grpc/status":
			hasStatus = true
		case "google.golang.org/protobuf/types/known/emptypb":
			hasEmptyPB = true
		}
	}

	// Find receiver type matching structName or svc.Name and existing methods.
	existingMethods := make(map[string]struct{})
	receiverType := structName
	hasStructName := false
	hasSvcName := false
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok {
					if ts.Name.Name == structName {
						hasStructName = true
					}
					if ts.Name.Name == svc.Name {
						hasSvcName = true
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil || len(d.Recv.List) == 0 {
				continue
			}
			recvName := extractReceiverTypeName(d.Recv.List[0].Type)
			if recvName == structName || recvName == svc.Name {
				existingMethods[d.Name.Name] = struct{}{}
			}
		}
	}
	if !hasStructName && hasSvcName {
		receiverType = svc.Name
	}

	var missing []ServiceMethod
	for _, m := range svc.Methods {
		if _, ok := existingMethods[m.Name]; !ok {
			missing = append(missing, m)
		}
	}
	if len(missing) == 0 {
		return existing, nil, nil
	}

	src := string(existing)
	var importsToAdd []string
	needContext := false
	needEmptyPB := false
	for _, m := range missing {
		if !m.ClientStreaming && !m.ServerStreaming {
			needContext = true
		}
		if isEmptyType(m.RequestType) || isEmptyType(m.ResponseType) {
			needEmptyPB = true
		}
	}
	if needContext && !hasContext {
		importsToAdd = append(importsToAdd, `"context"`)
	}
	if !hasPBImport {
		importsToAdd = append(importsToAdd, fmt.Sprintf(`%s %q`, pbAlias, goPkgPath))
	}
	if !hasCodes {
		importsToAdd = append(importsToAdd, `"google.golang.org/grpc/codes"`)
	}
	if !hasStatus {
		importsToAdd = append(importsToAdd, `"google.golang.org/grpc/status"`)
	}
	if needEmptyPB && !hasEmptyPB {
		importsToAdd = append(importsToAdd, `"google.golang.org/protobuf/types/known/emptypb"`)
	}

	if len(importsToAdd) > 0 {
		src = insertImports(src, importsToAdd)
	}

	var tail strings.Builder
	tail.WriteString(strings.TrimRight(src, "\n"))
	tail.WriteString("\n")
	added := make([]string, 0, len(missing))
	for _, m := range missing {
		tail.WriteString("\n")
		tail.WriteString(renderMethodStub(receiverType, svc.Name, pbAlias, m))
		added = append(added, svc.Name+"."+m.Name)
	}

	formatted, err := format.Source([]byte(tail.String()))
	if err != nil {
		return nil, nil, output.InternalError(fmt.Sprintf("format updated %s", filePath), err)
	}
	return formatted, added, nil
}

func renderMethodStub(receiverType, svcName, pbAlias string, m ServiceMethod) string {
	reqType := formatMessageType(pbAlias, m.RequestType)
	respType := formatMessageType(pbAlias, m.ResponseType)

	switch {
	case !m.ClientStreaming && !m.ServerStreaming:
		return fmt.Sprintf(
			"func (s *%s) %s(ctx context.Context, req *%s) (*%s, error) {\n\treturn nil, status.Errorf(codes.Unimplemented, \"method %s not implemented\")\n}\n",
			receiverType, m.Name, reqType, respType, m.Name,
		)
	case !m.ClientStreaming && m.ServerStreaming:
		return fmt.Sprintf(
			"func (s *%s) %s(req *%s, stream %s.%s_%sServer) error {\n\treturn status.Errorf(codes.Unimplemented, \"method %s not implemented\")\n}\n",
			receiverType, m.Name, reqType, pbAlias, svcName, m.Name, m.Name,
		)
	default:
		return fmt.Sprintf(
			"func (s *%s) %s(stream %s.%s_%sServer) error {\n\treturn status.Errorf(codes.Unimplemented, \"method %s not implemented\")\n}\n",
			receiverType, m.Name, pbAlias, svcName, m.Name, m.Name,
		)
	}
}

func formatMessageType(pbAlias, protoType string) string {
	if isEmptyType(protoType) {
		return "emptypb.Empty"
	}
	short := protoType
	if idx := strings.LastIndexByte(short, '.'); idx >= 0 {
		short = short[idx+1:]
	}
	return pbAlias + "." + short
}

func isEmptyType(protoType string) bool {
	return protoType == "google.protobuf.Empty" || protoType == ".google.protobuf.Empty"
}

func extractReceiverTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return extractReceiverTypeName(t.X)
	case *ast.Ident:
		return t.Name
	default:
		return ""
	}
}

func insertImports(src string, additions []string) string {
	block := "\t" + strings.Join(additions, "\n\t") + "\n"
	if idx := strings.Index(src, "import (\n"); idx >= 0 {
		insertAt := idx + len("import (\n")
		return src[:insertAt] + block + src[insertAt:]
	}
	if idx := strings.Index(src, "\n"); idx >= 0 {
		return src[:idx+1] + "\nimport (\n" + block + ")\n" + src[idx+1:]
	}
	return src
}
