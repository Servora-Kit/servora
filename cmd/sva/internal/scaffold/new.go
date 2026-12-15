package scaffold

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/workspacewrite"
	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/modfile"
)

const (
	DefaultMonolithRepo = "https://github.com/Servora-Kit/sva-layout-monolith.git"
	DefaultMicroRepo    = "https://github.com/Servora-Kit/sva-layout-micro.git"
)

// NewOptions configures sva new project initialization.
type NewOptions struct {
	Name      string
	TargetDir string
	Layout    project.LayoutKind
	Repo      string
	Ref       string
	Module    string
	Clean     bool
	DryRun    bool
	CacheDir  string
}

// NewResult summarizes a planned or applied project creation.
type NewResult struct {
	Name       string                     `json:"name" yaml:"name"`
	TargetDir  string                     `json:"target_dir" yaml:"target_dir"`
	Layout     project.LayoutKind         `json:"layout" yaml:"layout"`
	Module     string                     `json:"module" yaml:"module"`
	APIPackage string                     `json:"api_package" yaml:"api_package"`
	Clean      bool                       `json:"clean" yaml:"clean"`
	DryRun     bool                       `json:"dry_run" yaml:"dry_run"`
	Operations []workspacewrite.OpSummary `json:"operations" yaml:"operations"`
	Plan       workspacewrite.Plan        `json:"-" yaml:"-"`
	EmptyDirs  []string                   `json:"-" yaml:"-"`
}

var validIdentRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// BuildNewPlan resolves the layout template, rewrites module/package identifiers, and applies --clean in memory.
func BuildNewPlan(ctx context.Context, opts NewOptions) (*NewResult, error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, output.UsageError("project name is required")
	}
	shortName := sanitizeSlug(name)
	if shortName == "" {
		return nil, output.UsageError(fmt.Sprintf("invalid project name %q", name))
	}

	targetDir := opts.TargetDir
	if targetDir == "" {
		targetDir = name
	}
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return nil, output.InternalError("resolve target directory", err)
	}
	if project.DirExists(absTarget) {
		entries, rErr := os.ReadDir(absTarget)
		if rErr == nil && len(entries) > 0 {
			return nil, output.ConflictError(fmt.Sprintf("target directory %s already exists and is not empty", absTarget))
		}
	}

	modulePath := strings.TrimSpace(opts.Module)
	if modulePath == "" {
		modulePath = shortName
	}

	srcDir, cleanup, err := resolveTemplateSource(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	layout := opts.Layout
	if layout == "" {
		detected, dErr := project.DetectLayout(srcDir)
		if dErr != nil {
			return nil, dErr
		}
		layout = detected
	}

	files, modes, err := loadTemplateFiles(srcDir)
	if err != nil {
		return nil, err
	}

	srcModule := detectSourceModule(files["go.mod"])
	srcAPIPkg := detectSourceAPIPackage(files["api/gen/package.json"])
	targetAPIPkg := "@" + shortName + "/api"
	srcScopePrefix := scopePrefixOf(srcAPIPkg)
	targetScopePrefix := "@" + shortName + "/"

	rewriteProjectFiles(files, srcModule, modulePath, srcAPIPkg, targetAPIPkg, srcScopePrefix, targetScopePrefix)

	var emptyDirs []string
	if opts.Clean {
		emptyDirs, err = stripTodoExample(files, modes, layout, shortName, modulePath, targetAPIPkg)
		if err != nil {
			return nil, err
		}
	}

	paths := make([]string, 0, len(files))
	for rel := range files {
		paths = append(paths, rel)
	}
	slices.Sort(paths)

	plan := workspacewrite.Plan{
		RootDir: absTarget,
		Ops:     make([]workspacewrite.Op, 0, len(paths)),
	}
	for _, rel := range paths {
		mode := modes[rel]
		if mode == 0 {
			mode = 0o644
		}
		plan.Ops = append(plan.Ops, workspacewrite.Op{
			Path:    rel,
			Kind:    workspacewrite.OpCreate,
			Content: files[rel],
			Mode:    mode,
		})
	}

	return &NewResult{
		Name:       name,
		TargetDir:  absTarget,
		Layout:     layout,
		Module:     modulePath,
		APIPackage: targetAPIPkg,
		Clean:      opts.Clean,
		DryRun:     opts.DryRun,
		Operations: plan.Summaries(),
		Plan:       plan,
		EmptyDirs:  emptyDirs,
	}, nil
}

// ApplyNewPlan commits the generated project plan atomically and creates any empty layout marker directories (zero .gitkeep).
func ApplyNewPlan(res *NewResult) error {
	if res.DryRun {
		return nil
	}
	if err := workspacewrite.Apply(res.Plan); err != nil {
		return err
	}
	for _, relDir := range res.EmptyDirs {
		if err := os.MkdirAll(filepath.Join(res.TargetDir, filepath.FromSlash(relDir)), 0o755); err != nil {
			return output.InternalError(fmt.Sprintf("create directory %s", relDir), err)
		}
	}
	return nil
}

func resolveTemplateSource(ctx context.Context, opts NewOptions) (string, func(), error) {
	noop := func() {}
	repo := strings.TrimSpace(opts.Repo)
	if repo != "" && project.DirExists(repo) {
		abs, err := filepath.Abs(repo)
		if err != nil {
			return "", noop, output.InternalError("resolve local template path", err)
		}
		return abs, noop, nil
	}

	if repo == "" {
		switch opts.Layout {
		case project.LayoutMonolith:
			repo = DefaultMonolithRepo
		case project.LayoutMicro:
			repo = DefaultMicroRepo
		default:
			return "", noop, output.UsageError(fmt.Sprintf("unsupported layout %q (allowed: monolith, micro)", opts.Layout))
		}
	}

	ref := strings.TrimSpace(opts.Ref)
	if ref == "" {
		ref = "main"
	}

	cacheBase := opts.CacheDir
	if cacheBase == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			cacheBase = filepath.Join(dir, "sva", "templates")
		}
	}

	var dest string
	cleanup := noop
	if cacheBase != "" {
		key := sha256.Sum256([]byte(repo + "@" + ref))
		dest = filepath.Join(cacheBase, hex.EncodeToString(key[:8]))
		if project.DirExists(filepath.Join(dest, ".git")) {
			fetchCmd := exec.CommandContext(ctx, "git", "fetch", "--depth", "1", "origin", ref)
			fetchCmd.Dir = dest
			if fetchCmd.Run() == nil {
				resetCmd := exec.CommandContext(ctx, "git", "reset", "--hard", "FETCH_HEAD")
				resetCmd.Dir = dest
				_ = resetCmd.Run()
			}
			return dest, noop, nil
		}
		if err := os.MkdirAll(cacheBase, 0o755); err != nil {
			return "", noop, output.InternalError("create template cache dir", err)
		}
	} else {
		tmp, err := os.MkdirTemp("", "sva-tpl-*")
		if err != nil {
			return "", noop, output.InternalError("create temp template dir", err)
		}
		dest = tmp
		cleanup = func() { _ = os.RemoveAll(tmp) }
	}

	cloneCmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--branch", ref, repo, dest)
	if out, err := cloneCmd.CombinedOutput(); err != nil {
		cleanup()
		return "", noop, output.UnavailableError(fmt.Sprintf("clone template %s (%s): %s", repo, ref, strings.TrimSpace(string(out))), err)
	}
	return dest, cleanup, nil
}

func loadTemplateFiles(srcDir string) (map[string][]byte, map[string]fs.FileMode, error) {
	skipDirs := map[string]struct{}{
		".git":         {},
		"node_modules": {},
		"dist":         {},
		"bin":          {},
		"tmp":          {},
	}
	skipFiles := map[string]struct{}{
		".DS_Store":    {},
		".sva.lock":    {},
		"coverage.out": {},
	}

	files := make(map[string][]byte)
	modes := make(map[string]fs.FileMode)
	err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != srcDir {
				if _, skip := skipDirs[d.Name()]; skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if _, skip := skipFiles[d.Name()]; skip {
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[rel] = raw
		modes[rel] = info.Mode().Perm()
		return nil
	})
	if err != nil {
		return nil, nil, output.InternalError("read template files", err)
	}
	return files, modes, nil
}

func detectSourceModule(goMod []byte) string {
	if len(goMod) == 0 {
		return ""
	}
	mf, err := modfile.ParseLax("go.mod", goMod, nil)
	if err != nil || mf.Module == nil {
		return ""
	}
	return mf.Module.Mod.Path
}

func detectSourceAPIPackage(pkgJSON []byte) string {
	if len(pkgJSON) == 0 {
		return ""
	}
	var doc struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(pkgJSON, &doc); err != nil {
		return ""
	}
	return strings.TrimSpace(doc.Name)
}

func scopePrefixOf(pkg string) string {
	if !strings.HasPrefix(pkg, "@") {
		return ""
	}
	if idx := strings.IndexByte(pkg, '/'); idx > 1 {
		return pkg[:idx+1]
	}
	return ""
}

func rewriteProjectFiles(
	files map[string][]byte,
	srcModule, targetModule string,
	srcAPIPkg, targetAPIPkg string,
	srcScopePrefix, targetScopePrefix string,
) {
	for rel, raw := range files {
		if !isTextFile(rel) {
			continue
		}
		content := string(raw)
		if srcModule != "" && srcModule != targetModule {
			content = strings.ReplaceAll(content, srcModule, targetModule)
		}
		if srcAPIPkg != "" && srcAPIPkg != targetAPIPkg {
			content = strings.ReplaceAll(content, srcAPIPkg, targetAPIPkg)
		}
		if srcScopePrefix != "" && srcScopePrefix != targetScopePrefix {
			content = strings.ReplaceAll(content, srcScopePrefix, targetScopePrefix)
		}
		files[rel] = []byte(content)
	}
}

func stripTodoExample(
	files map[string][]byte,
	modes map[string]fs.FileMode,
	layout project.LayoutKind,
	shortName, modulePath, apiPkg string,
) ([]string, error) {
	for rel := range files {
		if strings.HasPrefix(rel, "proto/todo/") ||
			strings.HasPrefix(rel, "proto/app/todo/") ||
			strings.HasPrefix(rel, "api/gen/go/") ||
			strings.HasPrefix(rel, "api/gen/ts/") {
			delete(files, rel)
			delete(modes, rel)
		}
	}

	if layout == project.LayoutMicro {
		for rel := range files {
			if strings.HasPrefix(rel, "app/todo/") {
				delete(files, rel)
				delete(modes, rel)
			}
		}
		delete(files, "pnpm-lock.yaml")
		delete(modes, "pnpm-lock.yaml")
		if rawBuf, ok := files["buf.yaml"]; ok {
			updated, err := removeBufModulePath(rawBuf, "app/todo/service/internal/conf")
			if err != nil {
				return nil, err
			}
			files["buf.yaml"] = updated
		}
		if rawJust, ok := files["justfile"]; ok {
			files["justfile"] = []byte(strings.ReplaceAll(
				string(rawJust),
				"pnpm --dir app/todo/web run dev",
				"@echo \"No web app configured yet\"",
			))
		}
		if rawReadme, ok := files["README.md"]; ok {
			files["README.md"] = []byte(strings.ReplaceAll(string(rawReadme), "app/todo/web", "app/<service>/web"))
		}
		return []string{"app", "proto"}, nil
	}

	// Monolith --clean: strip todo business files & internal/assets and replace with clean runnable server + blank React app.
	for rel := range files {
		if strings.HasPrefix(rel, "internal/assets/") ||
			strings.HasPrefix(rel, "internal/conf/gen/") ||
			strings.HasPrefix(rel, "internal/service/todo") ||
			strings.HasPrefix(rel, "internal/biz/todo") ||
			strings.HasPrefix(rel, "internal/data/todo") ||
			rel == "web/src/api.ts" {
			delete(files, rel)
			delete(modes, rel)
		}
	}

	cleanFiles, err := renderCleanServiceFiles("", serviceTemplateData{
		ServiceName:         shortName,
		ServiceImportPrefix: modulePath,
		ConfPackage:         strings.ReplaceAll(shortName, "-", "_") + ".internal.conf",
		HTTPPort:            8000,
		GRPCPort:            9000,
	})
	if err != nil {
		return nil, err
	}
	for rel, content := range cleanFiles {
		files[rel] = content
		modes[rel] = 0o644
	}

	files["web/src/App.tsx"] = []byte(fmt.Sprintf(`export function App() {
  return (
    <main className="container">
      <h1>%s</h1>
      <p className="subtitle">Servora clean starter ready. Generated API package: %s</p>
    </main>
  );
}
`, shortName, apiPkg))
	files["web/index.html"] = []byte(fmt.Sprintf(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1.0" />
    <title>%s</title>
  </head>
  <body>
    <div id="root"></div>
    <script type="module" src="/src/main.tsx"></script>
  </body>
</html>
`, shortName))

	return []string{"proto"}, nil
}

func removeBufModulePath(raw []byte, targetPath string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, output.InternalError("parse buf.yaml", err)
	}
	if len(doc.Content) == 0 {
		return raw, nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "modules" {
			continue
		}
		seq := root.Content[i+1]
		filtered := make([]*yaml.Node, 0, len(seq.Content))
		for _, item := range seq.Content {
			if mappingFieldValue(item, "path") == targetPath {
				continue
			}
			filtered = append(filtered, item)
		}
		seq.Content = filtered
		break
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, output.InternalError("marshal buf.yaml", err)
	}
	return out, nil
}

func mappingFieldValue(node *yaml.Node, key string) string {
	if node.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1].Value
		}
	}
	return ""
}

func sanitizeSlug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = filepath.Base(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func isTextFile(rel string) bool {
	base := filepath.Base(rel)
	if base == "justfile" || base == ".gitignore" || base == "README.md" {
		return true
	}
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".go", ".mod", ".sum", ".proto", ".yaml", ".yml", ".json", ".toml", ".ts", ".tsx", ".js", ".mjs", ".css", ".html", ".md", ".txt", ".lock":
		return true
	default:
		return false
	}
}
