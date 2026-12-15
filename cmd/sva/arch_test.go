package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
)

func TestGoModPurity(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("go.mod")
	require.NoError(t, err)

	mf, err := modfile.Parse("go.mod", raw, nil)
	require.NoError(t, err)

	require.Equal(t, "github.com/Servora-Kit/servora/cmd/sva", mf.Module.Mod.Path)
	require.Empty(t, mf.Replace, "cmd/sva/go.mod must not contain replace directives so go install @latest works")
	require.Empty(t, mf.Exclude, "cmd/sva/go.mod must not contain exclude directives so go install @latest works")

	for _, req := range mf.Require {
		path := req.Mod.Path
		require.Falsef(t,
			path == "github.com/Servora-Kit/servora" || strings.HasPrefix(path, "github.com/Servora-Kit/servora/"),
			"cmd/sva must stay a pure leaf submodule without intra-repo servora require: %s",
			path,
		)
	}
}

func TestCoreEnginesPurity(t *testing.T) {
	t.Parallel()

	engineDirs := []string{
		"internal/project",
		"internal/scaffold",
		"internal/gen",
		"internal/proto",
		"internal/runner",
		"internal/upgrade",
		"internal/doctor",
	}

	fset := token.NewFileSet()
	for _, dir := range engineDirs {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}

		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}

			file, err := parser.ParseFile(fset, path, nil, 0)
			require.NoError(t, err)

			for _, imp := range file.Imports {
				impPath := strings.Trim(imp.Path.Value, `"`)
				require.Falsef(t,
					strings.HasPrefix(impPath, "github.com/spf13/") || strings.HasPrefix(impPath, "charm.land/"),
					"%s must not import CLI/TUI package %q",
					path, impPath,
				)
			}

			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.SelectorExpr:
					if ident, ok := node.X.(*ast.Ident); ok && ident.Name == "os" {
						require.NotEqual(t, "Stdout", node.Sel.Name, "%s must not write directly to os.Stdout", path)
						require.NotEqual(t, "Stdin", node.Sel.Name, "%s must not read directly from os.Stdin", path)
					}
				case *ast.CallExpr:
					sel, ok := node.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkgIdent, ok := sel.X.(*ast.Ident)
					if !ok || pkgIdent.Name != "exec" {
						return true
					}
					var cmdArg ast.Expr
					switch {
					case sel.Sel.Name == "Command" && len(node.Args) >= 1:
						cmdArg = node.Args[0]
					case sel.Sel.Name == "CommandContext" && len(node.Args) >= 2:
						cmdArg = node.Args[1]
					}
					if lit, ok := cmdArg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						require.NotEqual(t, `"just"`, lit.Value, "%s must not shell out to just", path)
					}
				}
				return true
			})
			return nil
		})
		require.NoError(t, err)
	}
}
