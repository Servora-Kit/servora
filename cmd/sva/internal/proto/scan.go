// Package proto generates AIP-191 .proto files, scans service protos, and incrementally stubs Go service methods via go/ast.
package proto

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/bufbuild/protocompile/ast"
	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"
)

// ServiceMethod describes one parsed RPC method inside a .proto service.
type ServiceMethod struct {
	Name            string
	RequestType     string
	ResponseType    string
	ClientStreaming bool
	ServerStreaming bool
}

// ServiceDef describes one parsed service declaration inside a .proto file.
type ServiceDef struct {
	Name    string
	Methods []ServiceMethod
}

// ProtoFileInfo captures parsed metadata from a .proto source file without needing full import resolution.
type ProtoFileInfo struct {
	RelPath       string       `json:"path" yaml:"path"`
	Package       string       `json:"package" yaml:"package"`
	GoPackagePath string       `json:"go_package_path" yaml:"go_package_path"`
	GoPackageName string       `json:"go_package_name" yaml:"go_package_name"`
	Services      []ServiceDef `json:"services" yaml:"services"`
}

// ParseProtoFile parses a single .proto AST cleanly using protocompile/parser (works offline without BSR cache).
func ParseProtoFile(rootDir, protoPath string) (*ProtoFileInfo, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, output.InternalError("resolve root dir", err)
	}
	absProto := protoPath
	if !filepath.IsAbs(absProto) {
		absProto = filepath.Join(absRoot, filepath.FromSlash(protoPath))
	}
	f, err := os.Open(absProto)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, output.NotFoundError(fmt.Sprintf("proto file not found: %s", protoPath))
		}
		return nil, output.InternalError("open proto file", err)
	}
	defer func() { _ = f.Close() }()

	handler := reporter.NewHandler(nil)
	fileNode, err := parser.Parse(absProto, f, handler)
	if err != nil {
		return nil, output.UsageError(fmt.Sprintf("parse proto %s: %v", protoPath, err))
	}

	rel, err := filepath.Rel(absRoot, absProto)
	if err != nil {
		rel = protoPath
	}
	info := &ProtoFileInfo{
		RelPath: filepath.ToSlash(rel),
	}

	for _, decl := range fileNode.Decls {
		switch node := decl.(type) {
		case *ast.PackageNode:
			info.Package = string(node.Name.AsIdentifier())
		case *ast.OptionNode:
			if optionName(node) == "go_package" {
				if val, ok := node.Val.Value().(string); ok {
					info.GoPackagePath, info.GoPackageName = splitGoPackage(val)
				}
			}
		case *ast.ServiceNode:
			svc := ServiceDef{Name: node.Name.Val}
			for _, sdecl := range node.Decls {
				rpc, ok := sdecl.(*ast.RPCNode)
				if !ok {
					continue
				}
				svc.Methods = append(svc.Methods, ServiceMethod{
					Name:            rpc.Name.Val,
					RequestType:     string(rpc.Input.MessageType.AsIdentifier()),
					ResponseType:    string(rpc.Output.MessageType.AsIdentifier()),
					ClientStreaming: rpc.Input.Stream != nil,
					ServerStreaming: rpc.Output.Stream != nil,
				})
			}
			info.Services = append(info.Services, svc)
		}
	}
	return info, nil
}

// ScanServiceProtos walks proto/ and returns all .proto files that declare at least one service.
func ScanServiceProtos(rootDir string) ([]*ProtoFileInfo, error) {
	protoRoot := filepath.Join(rootDir, "proto")
	if _, err := os.Stat(protoRoot); os.IsNotExist(err) {
		return nil, nil
	}

	var results []*ProtoFileInfo
	err := filepath.WalkDir(protoRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".proto") {
			return walkErr
		}
		info, pErr := ParseProtoFile(rootDir, p)
		if pErr != nil {
			return nil
		}
		if len(info.Services) > 0 {
			results = append(results, info)
		}
		return nil
	})
	if err != nil {
		return nil, output.InternalError("scan proto directory", err)
	}
	slices.SortFunc(results, func(a, b *ProtoFileInfo) int {
		return strings.Compare(a.RelPath, b.RelPath)
	})
	return results, nil
}

func optionName(node *ast.OptionNode) string {
	parts := make([]string, 0, len(node.Name.Parts))
	for _, p := range node.Name.Parts {
		parts = append(parts, p.Value())
	}
	return strings.Join(parts, ".")
}

func splitGoPackage(raw string) (importPath, alias string) {
	if idx := strings.IndexByte(raw, ';'); idx >= 0 {
		return raw[:idx], raw[idx+1:]
	}
	parts := strings.Split(raw, "/")
	return raw, parts[len(parts)-1]
}

var nonAlnumRe = regexp.MustCompile(`[^a-zA-Z0-9]+`)

func toPascalCase(s string) string {
	tokens := nonAlnumRe.Split(s, -1)
	var b strings.Builder
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		b.WriteString(strings.ToUpper(tok[:1]))
		if len(tok) > 1 {
			b.WriteString(strings.ToLower(tok[1:]))
		}
	}
	return b.String()
}

func toSnakeCase(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r - 'A' + 'a')
		} else if r == '-' {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
