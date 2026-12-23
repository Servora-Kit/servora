package main

import (
	"bytes"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
	"text/template"
)

func TestRedactTemplateCompilesWithMultipleOptionalFields(t *testing.T) {
	t.Parallel()

	tpl, err := template.New("redact").Parse(redactTpl)
	if err != nil {
		t.Fatalf("parse template: %v", err)
	}

	data := &ProtoFileData{
		Source:  "multi_optional.proto",
		Package: "multiopt",
		Imports: map[string]string{
			"proto": "google.golang.org/protobuf/proto",
		},
		Messages: []*MessageData{
			{
				Name: "Credentials",
				Fields: []*FieldData{
					{
						Name:           "Token",
						Redact:         true,
						IsOptional:     true,
						FieldGoType:    "string",
						RedactionValue: "`[REDACTED]`",
					},
					{
						Name:           "WebhookSecret",
						Redact:         true,
						IsOptional:     true,
						FieldGoType:    "string",
						RedactionValue: "`[REDACTED]`",
					},
					{
						Name:           "PinCode",
						Redact:         true,
						IsOptional:     true,
						FieldGoType:    "int32",
						RedactionValue: "0",
					},
				},
			},
		},
	}

	var buf bytes.Buffer
	if err := tpl.Execute(&buf, data); err != nil {
		t.Fatalf("execute template: %v", err)
	}

	fset := token.NewFileSet()
	genFile, err := parser.ParseFile(fset, "multi_optional.pb.redact.go", buf.String(), parser.AllErrors)
	if err != nil {
		t.Fatalf("parse generated code: %v\n%s", err, buf.String())
	}

	// Provide minimal stub declarations for the message and proto.Clone so go/types checks variable scoping.
	const stubSrc = `package multiopt
type Credentials struct {
	Token         *string
	WebhookSecret *string
	PinCode       *int32
}
func (*Credentials) String() string { return "" }
`
	stubFile, err := parser.ParseFile(fset, "stub.go", stubSrc, parser.AllErrors)
	if err != nil {
		t.Fatalf("parse stub: %v", err)
	}
	// Replace google.golang.org/protobuf/proto import in AST with a local stub so typecheck needs no external loader.
	genFile.Imports = nil
	genFile.Decls = filterOutImports(genFile.Decls)
	const protoStub = `package multiopt
var proto = struct{ Clone func(any) any }{ Clone: func(v any) any { return v } }
`
	protoStubFile, err := parser.ParseFile(fset, "proto_stub.go", protoStub, parser.AllErrors)
	if err != nil {
		t.Fatalf("parse proto stub: %v", err)
	}

	conf := types.Config{Importer: importer.Default()}
	if _, err := conf.Check("multiopt", fset, []*ast.File{stubFile, protoStubFile, genFile}, nil); err != nil {
		t.Fatalf("typecheck generated redact file failed: %v\n%s", err, buf.String())
	}
}

func filterOutImports(decls []ast.Decl) []ast.Decl {
	out := make([]ast.Decl, 0, len(decls))
	for _, d := range decls {
		if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.IMPORT {
			continue
		}
		out = append(out, d)
	}
	return out
}
