package scaffold

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"golang.org/x/mod/modfile"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

var protoGoPackageRe = regexp.MustCompile(`(?m)^([ \t]*option[ \t]+go_package[ \t]*=[ \t]*")([^"]+)("[ \t]*;)`)

type spanEdit struct {
	start int
	end   int
	repl  []byte
}

func rewriteProjectFiles(
	files map[string][]byte,
	srcModule, targetModule string,
	srcAPIPkg, targetAPIPkg string,
	srcScopePrefix, targetScopePrefix string,
) error {
	paths := make([]string, 0, len(files))
	for rel := range files {
		paths = append(paths, rel)
	}
	slices.Sort(paths)

	for _, rel := range paths {
		if skipRewriteFile(rel) {
			continue
		}

		raw := files[rel]
		var (
			updated []byte
			err     error
		)

		switch {
		case rel == "go.mod" || strings.HasSuffix(rel, "/go.mod"):
			updated, err = rewriteGoMod(rel, raw, srcModule, targetModule)
		case strings.HasSuffix(rel, ".proto"):
			updated = rewriteProtoGoPackage(raw, srcModule, targetModule)
		case strings.HasSuffix(rel, ".go"):
			updated, err = rewriteGoSource(rel, raw, srcModule, targetModule)
		case rel == "package.json" || strings.HasSuffix(rel, "/package.json"):
			updated = rewritePackageJSON(raw, srcAPIPkg, targetAPIPkg, srcScopePrefix, targetScopePrefix)
		case rel == "pnpm-lock.yaml" || strings.HasSuffix(rel, "/pnpm-lock.yaml"):
			updated = rewritePnpmLock(raw, srcAPIPkg, targetAPIPkg)
		case isFrontendSourceFile(rel):
			updated = rewriteFrontendSource(raw, srcAPIPkg, targetAPIPkg, srcScopePrefix, targetScopePrefix)
		case filepath.Base(rel) == "README.md":
			updated = rewriteReadme(raw, srcModule, targetModule, srcAPIPkg, targetAPIPkg)
		default:
			continue
		}
		if err != nil {
			return err
		}
		files[rel] = updated
	}
	return nil
}

func skipRewriteFile(rel string) bool {
	return strings.HasPrefix(rel, "api/gen/ts/") ||
		rel == "openapi.yaml" || strings.HasSuffix(rel, "/openapi.yaml") ||
		rel == "go.sum" || strings.HasSuffix(rel, "/go.sum") ||
		rel == "buf.lock" || strings.HasSuffix(rel, "/buf.lock")
}

func isFrontendSourceFile(rel string) bool {
	if strings.HasPrefix(rel, "api/gen/") {
		return false
	}
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".html":
		return true
	default:
		return false
	}
}

func rewriteModulePath(value, srcModule, targetModule string) (string, bool) {
	if srcModule == "" || targetModule == "" || srcModule == targetModule {
		return value, false
	}
	if value == srcModule {
		return targetModule, true
	}
	if strings.HasPrefix(value, srcModule+"/") {
		return targetModule + value[len(srcModule):], true
	}
	return value, false
}

func rewriteGoPackageValue(value, srcModule, targetModule string) (string, bool) {
	importPath, pkgAlias, hasAlias := strings.Cut(value, ";")
	rewritten, changed := rewriteModulePath(importPath, srcModule, targetModule)
	if !changed {
		return value, false
	}
	if hasAlias {
		return rewritten + ";" + pkgAlias, true
	}
	return rewritten, true
}

func rewriteGoMod(rel string, raw []byte, srcModule, targetModule string) ([]byte, error) {
	if srcModule == "" || targetModule == "" || srcModule == targetModule {
		return raw, nil
	}
	mf, err := modfile.ParseLax(rel, raw, nil)
	if err != nil {
		return nil, output.InternalError(fmt.Sprintf("parse %s", rel), err)
	}

	changed := false
	if mf.Module != nil {
		if next, ok := rewriteModulePath(mf.Module.Mod.Path, srcModule, targetModule); ok {
			if err := mf.AddModuleStmt(next); err != nil {
				return nil, output.InternalError(fmt.Sprintf("update module path in %s", rel), err)
			}
			changed = true
		}
	}

	type reqChange struct {
		oldPath string
		newPath string
		version string
	}
	var reqChanges []reqChange
	for _, req := range mf.Require {
		if next, ok := rewriteModulePath(req.Mod.Path, srcModule, targetModule); ok {
			reqChanges = append(reqChanges, reqChange{
				oldPath: req.Mod.Path,
				newPath: next,
				version: req.Mod.Version,
			})
		}
	}
	for _, rc := range reqChanges {
		if err := mf.DropRequire(rc.oldPath); err != nil {
			return nil, output.InternalError(fmt.Sprintf("drop require %s in %s", rc.oldPath, rel), err)
		}
		if err := mf.AddRequire(rc.newPath, rc.version); err != nil {
			return nil, output.InternalError(fmt.Sprintf("add require %s in %s", rc.newPath, rel), err)
		}
		changed = true
	}

	type repChange struct {
		oldPath string
		oldVer  string
		newOld  string
		newPath string
		newVer  string
	}
	var repChanges []repChange
	for _, rep := range mf.Replace {
		newOld, oldChanged := rewriteModulePath(rep.Old.Path, srcModule, targetModule)
		newTarget, targetChanged := rewriteModulePath(rep.New.Path, srcModule, targetModule)
		if oldChanged || targetChanged {
			repChanges = append(repChanges, repChange{
				oldPath: rep.Old.Path,
				oldVer:  rep.Old.Version,
				newOld:  newOld,
				newPath: newTarget,
				newVer:  rep.New.Version,
			})
		}
	}
	for _, rc := range repChanges {
		if err := mf.DropReplace(rc.oldPath, rc.oldVer); err != nil {
			return nil, output.InternalError(fmt.Sprintf("drop replace %s in %s", rc.oldPath, rel), err)
		}
		if err := mf.AddReplace(rc.newOld, rc.oldVer, rc.newPath, rc.newVer); err != nil {
			return nil, output.InternalError(fmt.Sprintf("add replace %s in %s", rc.newOld, rel), err)
		}
		changed = true
	}

	if !changed {
		return raw, nil
	}
	mf.Cleanup()
	formatted, err := mf.Format()
	if err != nil {
		return nil, output.InternalError(fmt.Sprintf("format %s", rel), err)
	}
	return formatted, nil
}

func rewriteProtoGoPackage(raw []byte, srcModule, targetModule string) []byte {
	if srcModule == "" || targetModule == "" || srcModule == targetModule {
		return raw
	}
	return protoGoPackageRe.ReplaceAllFunc(raw, func(match []byte) []byte {
		sub := protoGoPackageRe.FindSubmatch(match)
		if len(sub) != 4 {
			return match
		}
		next, changed := rewriteGoPackageValue(string(sub[2]), srcModule, targetModule)
		if !changed {
			return match
		}
		var out bytes.Buffer
		out.Write(sub[1])
		out.WriteString(next)
		out.Write(sub[3])
		return out.Bytes()
	})
}

func rewriteGoSource(rel string, raw []byte, srcModule, targetModule string) ([]byte, error) {
	if srcModule == "" || targetModule == "" || srcModule == targetModule {
		return raw, nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, raw, parser.ParseComments)
	if err != nil {
		return nil, output.InternalError(fmt.Sprintf("parse Go source %s", rel), err)
	}

	var edits []spanEdit

	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}

		switch genDecl.Tok {
		case token.IMPORT:
			importEdits, iErr := buildImportEdits(fset, file, genDecl, srcModule, targetModule)
			if iErr != nil {
				return nil, iErr
			}
			edits = append(edits, importEdits...)
		case token.CONST:
			descEdits, dErr := buildRawDescEdits(fset, rel, genDecl, srcModule, targetModule)
			if dErr != nil {
				return nil, dErr
			}
			edits = append(edits, descEdits...)
		}
	}

	if len(edits) == 0 {
		return raw, nil
	}

	patched := applySpanEdits(raw, edits)
	formatted, err := format.Source(patched)
	if err != nil {
		return nil, output.InternalError(fmt.Sprintf("format rewritten Go source %s", rel), err)
	}
	return formatted, nil
}

type importSpecItem struct {
	alias string
	path  string
}

func buildImportEdits(
	fset *token.FileSet,
	file *ast.File,
	decl *ast.GenDecl,
	srcModule, targetModule string,
) ([]spanEdit, error) {
	if !decl.Lparen.IsValid() {
		var edits []spanEdit
		for _, spec := range decl.Specs {
			imp := spec.(*ast.ImportSpec)
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if next, changed := rewriteModulePath(impPath, srcModule, targetModule); changed {
				edits = append(edits, spanEdit{
					start: fset.Position(imp.Path.Pos()).Offset,
					end:   fset.Position(imp.Path.End()).Offset,
					repl:  []byte(strconv.Quote(next)),
				})
			}
		}
		return edits, nil
	}

	// Partition specs inside import (...) into contiguous groups separated by blank lines.
	var groups [][]*ast.ImportSpec
	for _, spec := range decl.Specs {
		imp := spec.(*ast.ImportSpec)
		if len(groups) == 0 {
			groups = append(groups, []*ast.ImportSpec{imp})
			continue
		}
		lastGroup := groups[len(groups)-1]
		prev := lastGroup[len(lastGroup)-1]
		if fset.Position(imp.Pos()).Line > fset.Position(prev.End()).Line+1 {
			groups = append(groups, []*ast.ImportSpec{imp})
		} else {
			groups[len(groups)-1] = append(lastGroup, imp)
		}
	}

	var edits []spanEdit
	for _, group := range groups {
		groupChanged := false
		hasComments := hasCommentsInRange(file, group[0].Pos(), group[len(group)-1].End())
		items := make([]importSpecItem, 0, len(group))

		for _, imp := range group {
			if imp.Doc != nil || imp.Comment != nil {
				hasComments = true
			}
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return nil, output.InternalError("unquote import path", err)
			}
			next, changed := rewriteModulePath(impPath, srcModule, targetModule)
			if changed {
				groupChanged = true
			}
			alias := ""
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			items = append(items, importSpecItem{alias: alias, path: next})
		}

		if !groupChanged {
			continue
		}

		if hasComments {
			for idx, imp := range group {
				impPath, _ := strconv.Unquote(imp.Path.Value)
				if items[idx].path != impPath {
					edits = append(edits, spanEdit{
						start: fset.Position(imp.Path.Pos()).Offset,
						end:   fset.Position(imp.Path.End()).Offset,
						repl:  []byte(strconv.Quote(items[idx].path)),
					})
				}
			}
			continue
		}

		edits = append(edits, spanEdit{
			start: fset.Position(group[0].Pos()).Offset,
			end:   fset.Position(group[len(group)-1].End()).Offset,
			repl:  formatImportGroup(items),
		})
	}
	return edits, nil
}

func formatImportGroup(items []importSpecItem) []byte {
	slices.SortFunc(items, func(a, b importSpecItem) int {
		if c := cmp.Compare(a.path, b.path); c != 0 {
			return c
		}
		return cmp.Compare(a.alias, b.alias)
	})

	var buf bytes.Buffer
	for i, item := range items {
		if i > 0 {
			buf.WriteString("\n\t")
		}
		if item.alias != "" {
			buf.WriteString(item.alias)
			buf.WriteByte(' ')
		}
		buf.WriteString(strconv.Quote(item.path))
	}
	return buf.Bytes()
}

func hasCommentsInRange(file *ast.File, start, end token.Pos) bool {
	for _, cg := range file.Comments {
		if cg.Pos() >= start && cg.End() <= end {
			return true
		}
	}
	return false
}

func buildRawDescEdits(
	fset *token.FileSet,
	rel string,
	decl *ast.GenDecl,
	srcModule, targetModule string,
) ([]spanEdit, error) {
	var edits []spanEdit
	for _, spec := range decl.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
			continue
		}
		name := vs.Names[0].Name
		if !strings.HasPrefix(name, "file_") || !strings.HasSuffix(name, "_rawDesc") {
			continue
		}

		rawBytes, ok := evalStringConcatExpr(vs.Values[0])
		if !ok {
			continue
		}

		desc := &descriptorpb.FileDescriptorProto{}
		if err := (proto.UnmarshalOptions{AllowPartial: true}).Unmarshal(rawBytes, desc); err != nil {
			return nil, output.InternalError(fmt.Sprintf("unmarshal rawDesc %s in %s", name, rel), err)
		}
		oldGoPkg := desc.GetOptions().GetGoPackage()
		newGoPkg, changed := rewriteGoPackageValue(oldGoPkg, srcModule, targetModule)
		if !changed {
			continue
		}

		desc.Options.GoPackage = proto.String(newGoPkg)
		marshaled, err := (proto.MarshalOptions{AllowPartial: true, Deterministic: true}).Marshal(desc)
		if err != nil {
			return nil, output.InternalError(fmt.Sprintf("marshal rawDesc %s in %s", name, rel), err)
		}

		var lit bytes.Buffer
		lit.WriteString(`""`)
		for _, line := range bytes.SplitAfter(marshaled, []byte{'\x0a'}) {
			lit.WriteString(" +\n\t")
			_, _ = fmt.Fprintf(&lit, "%q", line)
		}

		edits = append(edits, spanEdit{
			start: fset.Position(vs.Values[0].Pos()).Offset,
			end:   fset.Position(vs.Values[0].End()).Offset,
			repl:  lit.Bytes(),
		})
	}
	return edits, nil
}

func evalStringConcatExpr(expr ast.Expr) ([]byte, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return nil, false
		}
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			return nil, false
		}
		return []byte(s), true
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil, false
		}
		left, ok := evalStringConcatExpr(e.X)
		if !ok {
			return nil, false
		}
		right, ok := evalStringConcatExpr(e.Y)
		if !ok {
			return nil, false
		}
		out := make([]byte, 0, len(left)+len(right))
		out = append(out, left...)
		out = append(out, right...)
		return out, true
	case *ast.ParenExpr:
		return evalStringConcatExpr(e.X)
	default:
		return nil, false
	}
}

func applySpanEdits(raw []byte, edits []spanEdit) []byte {
	ordered := slices.Clone(edits)
	slices.SortFunc(ordered, func(a, b spanEdit) int {
		return cmp.Compare(b.start, a.start)
	})
	out := slices.Clone(raw)
	for _, edit := range ordered {
		next := make([]byte, 0, len(out)-(edit.end-edit.start)+len(edit.repl))
		next = append(next, out[:edit.start]...)
		next = append(next, edit.repl...)
		next = append(next, out[edit.end:]...)
		out = next
	}
	return out
}

func rewritePackageJSON(raw []byte, srcAPIPkg, targetAPIPkg, srcScopePrefix, targetScopePrefix string) []byte {
	content := string(raw)
	if srcAPIPkg != "" && targetAPIPkg != "" && srcAPIPkg != targetAPIPkg {
		content = strings.ReplaceAll(content, `"`+srcAPIPkg+`"`, `"`+targetAPIPkg+`"`)
	}
	if srcScopePrefix != "" && targetScopePrefix != "" && srcScopePrefix != targetScopePrefix {
		content = strings.ReplaceAll(content, `"`+srcScopePrefix, `"`+targetScopePrefix)
	}
	return []byte(content)
}

func rewritePnpmLock(raw []byte, srcAPIPkg, targetAPIPkg string) []byte {
	if srcAPIPkg == "" || targetAPIPkg == "" || srcAPIPkg == targetAPIPkg {
		return raw
	}
	content := string(raw)
	content = strings.ReplaceAll(content, `'`+srcAPIPkg+`'`, `'`+targetAPIPkg+`'`)
	content = strings.ReplaceAll(content, `"`+srcAPIPkg+`"`, `"`+targetAPIPkg+`"`)
	return []byte(content)
}

func rewriteFrontendSource(raw []byte, srcAPIPkg, targetAPIPkg, srcScopePrefix, targetScopePrefix string) []byte {
	content := string(raw)
	if srcAPIPkg != "" && targetAPIPkg != "" && srcAPIPkg != targetAPIPkg {
		for _, quote := range []string{`"`, `'`} {
			content = strings.ReplaceAll(content, quote+srcAPIPkg+quote, quote+targetAPIPkg+quote)
			content = strings.ReplaceAll(content, quote+srcAPIPkg+`/`, quote+targetAPIPkg+`/`)
		}
	}
	if srcScopePrefix != "" && targetScopePrefix != "" && srcScopePrefix != targetScopePrefix {
		for _, quote := range []string{`"`, `'`} {
			content = strings.ReplaceAll(content, quote+srcScopePrefix, quote+targetScopePrefix)
		}
	}
	return []byte(content)
}

func rewriteReadme(raw []byte, srcModule, targetModule, srcAPIPkg, targetAPIPkg string) []byte {
	content := string(raw)
	if srcModule != "" && targetModule != "" && srcModule != targetModule {
		content = strings.ReplaceAll(content, srcModule, targetModule)
	}
	if srcAPIPkg != "" && targetAPIPkg != "" && srcAPIPkg != targetAPIPkg {
		content = strings.ReplaceAll(content, srcAPIPkg, targetAPIPkg)
	}
	return []byte(content)
}
