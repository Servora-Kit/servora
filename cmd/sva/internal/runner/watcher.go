package runner

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/fsnotify/fsnotify"
)

var ignoredDirNames = map[string]struct{}{
	".git":         {},
	"node_modules": {},
	"dist":         {},
	"bin":          {},
	"tmp":          {},
	".next":        {},
	"vendor":       {},
	".idea":        {},
	".vscode":      {},
}

var watchedFileExts = map[string]struct{}{
	".go":   {},
	".yaml": {},
	".yml":  {},
	".json": {},
	".toml": {},
	".mod":  {},
	".sum":  {},
	".tmpl": {},
	".sql":  {},
}

type recursiveWatcher struct {
	rootDir string
	watcher *fsnotify.Watcher
}

func newRecursiveWatcher(rootDir string) (*recursiveWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, output.InternalError("create file watcher", err)
	}
	rw := &recursiveWatcher{
		rootDir: rootDir,
		watcher: w,
	}
	if err := rw.addTree(rootDir); err != nil {
		_ = w.Close()
		return nil, err
	}
	return rw, nil
}

func (rw *recursiveWatcher) Close() error {
	return rw.watcher.Close()
}

func (rw *recursiveWatcher) addTree(startDir string) error {
	return filepath.WalkDir(startDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		if p != rw.rootDir && shouldIgnoreDir(rw.rootDir, p) {
			return filepath.SkipDir
		}
		_ = rw.watcher.Add(p)
		return nil
	})
}

func shouldIgnoreDir(rootDir, absPath string) bool {
	base := filepath.Base(absPath)
	if _, skip := ignoredDirNames[base]; skip {
		return true
	}
	rel, err := filepath.Rel(rootDir, absPath)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	if rel == "web" || strings.HasPrefix(rel, "web/") || rel == "api/gen/ts" || strings.HasPrefix(rel, "api/gen/ts/") {
		return true
	}
	// Skip app/<svc>/web in micro repositories.
	parts := strings.Split(rel, "/")
	if len(parts) >= 3 && parts[0] == "app" && parts[2] == "web" {
		return true
	}
	return false
}

func shouldIgnoreFile(rootDir, absPath string) bool {
	rel, err := filepath.Rel(rootDir, absPath)
	if err != nil {
		return true
	}
	rel = filepath.ToSlash(rel)
	if strings.HasPrefix(rel, "..") {
		return true
	}
	parts := strings.Split(rel, "/")
	for i := 0; i < len(parts)-1; i++ {
		if _, skip := ignoredDirNames[parts[i]]; skip {
			return true
		}
	}
	if parts[0] == "web" || strings.HasPrefix(rel, "api/gen/ts/") {
		return true
	}
	if len(parts) >= 3 && parts[0] == "app" && parts[2] == "web" {
		return true
	}

	base := filepath.Base(absPath)
	if strings.HasPrefix(base, ".") || strings.HasSuffix(base, "~") || strings.HasSuffix(base, ".next") || strings.HasSuffix(base, ".tmp") {
		return true
	}
	if strings.HasSuffix(base, "_test.go") || strings.HasSuffix(strings.ToLower(base), ".md") {
		return true
	}

	// Any non-hidden file under configs/ is relevant to service restart.
	if slices.Contains(parts, "configs") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(base))
	_, ok := watchedFileExts[ext]
	return !ok
}

type depGraphCache struct {
	rootDir  string
	rootMod  string
	mu       sync.Mutex
	depsByID map[string]map[string]struct{}
}

func newDepGraphCache(rootDir string) *depGraphCache {
	modPath, _ := project.ReadModulePath(rootDir)
	return &depGraphCache{
		rootDir:  rootDir,
		rootMod:  modPath,
		depsByID: make(map[string]map[string]struct{}),
	}
}

func (c *depGraphCache) invalidateAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.depsByID)
}

func (c *depGraphCache) invalidateService(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.depsByID, name)
}

// resolveAffected returns the subset of running services impacted by changedPaths.
func (c *depGraphCache) resolveAffected(ctx context.Context, running []project.ServiceInfo, changedPaths []string) []project.ServiceInfo {
	if len(running) <= 1 {
		return running
	}

	byName := make(map[string]project.ServiceInfo, len(running))
	for _, svc := range running {
		byName[svc.Name] = svc
	}

	affected := make(map[string]struct{}, len(running))
	var sharedPkgDirs []string
	hitAll := false

	for _, absPath := range changedPaths {
		rel, err := filepath.Rel(c.rootDir, absPath)
		if err != nil {
			hitAll = true
			break
		}
		rel = filepath.ToSlash(rel)
		if rel == "go.mod" || rel == "go.sum" {
			c.invalidateAll()
			hitAll = true
			break
		}

		// Direct hit under app/<svc>/service/... -> only restart <svc> if running.
		if rest, ok := strings.CutPrefix(rel, "app/"); ok {
			parts := strings.SplitN(rest, "/", 3)
			if len(parts) >= 2 && parts[1] == "service" {
				svcName := parts[0]
				if _, ok := byName[svcName]; ok {
					c.invalidateService(svcName)
					affected[svcName] = struct{}{}
				}
				continue
			}
		}

		// Shared root Go package (e.g. api/gen/go/** or shared packages) -> resolve via go list -deps.
		if strings.HasSuffix(rel, ".go") && c.rootMod != "" {
			dirRel := filepath.ToSlash(filepath.Dir(rel))
			if dirRel == "." {
				sharedPkgDirs = append(sharedPkgDirs, c.rootMod)
			} else {
				sharedPkgDirs = append(sharedPkgDirs, c.rootMod+"/"+dirRel)
			}
		} else {
			hitAll = true
		}
	}

	if hitAll {
		return running
	}

	if len(sharedPkgDirs) > 0 {
		for _, svc := range running {
			if _, already := affected[svc.Name]; already {
				continue
			}
			deps, err := c.serviceDeps(ctx, svc)
			if err != nil {
				// Conservative fallback when go list fails (e.g. syntax error in shared pkg).
				affected[svc.Name] = struct{}{}
				continue
			}
			for _, importPath := range sharedPkgDirs {
				if _, used := deps[importPath]; used {
					affected[svc.Name] = struct{}{}
					break
				}
			}
		}
	}

	result := make([]project.ServiceInfo, 0, len(affected))
	for _, svc := range running {
		if _, ok := affected[svc.Name]; ok {
			result = append(result, svc)
		}
	}
	return result
}

func (c *depGraphCache) serviceDeps(ctx context.Context, svc project.ServiceInfo) (map[string]struct{}, error) {
	c.mu.Lock()
	cached, ok := c.depsByID[svc.Name]
	c.mu.Unlock()
	if ok {
		return cached, nil
	}

	cmd := exec.CommandContext(ctx, "go", "list", "-f", `{{.ImportPath}}{{"\n"}}{{join .Deps "\n"}}`, "./cmd/server")
	cmd.Dir = svc.Dir
	cmd.Env = project.SetEnv(os.Environ(), "GOWORK", "off")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}

	deps := make(map[string]struct{})
	for _, line := range strings.Split(out.String(), "\n") {
		if pkg := strings.TrimSpace(line); pkg != "" {
			deps[pkg] = struct{}{}
		}
	}

	c.mu.Lock()
	c.depsByID[svc.Name] = deps
	c.mu.Unlock()
	return deps, nil
}
