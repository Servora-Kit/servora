// Package upgrade aligns servora root, submodule, tool plugin, and optional frontend @servora/proto-utils versions.
package upgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/workspacewrite"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

const (
	ServoraRootModule = "github.com/Servora-Kit/servora"
	WebProtoUtilsPkg  = "@servora/proto-utils"
)

// Options configures an upgrade plan.
type Options struct {
	RootDir    string
	Target     string
	Web        bool
	WebVersion string
	DryRun     bool
	SkipTidy   bool
}

// ModuleChange records one go.mod require update.
type ModuleChange struct {
	Module     string `json:"module" yaml:"module"`
	OldVersion string `json:"old_version" yaml:"old_version"`
	NewVersion string `json:"new_version" yaml:"new_version"`
}

// WebChange records one package.json @servora/proto-utils update.
type WebChange struct {
	File       string `json:"file" yaml:"file"`
	Package    string `json:"package" yaml:"package"`
	OldVersion string `json:"old_version" yaml:"old_version"`
	NewVersion string `json:"new_version" yaml:"new_version"`
}

// Result summarizes planned or applied upgrades.
type Result struct {
	TargetVersion string              `json:"target_version" yaml:"target_version"`
	DryRun        bool                `json:"dry_run" yaml:"dry_run"`
	GoChanges     []ModuleChange      `json:"go_changes" yaml:"go_changes"`
	WebChanges    []WebChange         `json:"web_changes,omitempty" yaml:"web_changes,omitempty"`
	Plan          workspacewrite.Plan `json:"-" yaml:"-"`
}

// ListAvailableVersions queries the Go module proxy for available Servora tags, newest first.
func ListAvailableVersions(ctx context.Context, rootDir string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-m", "-versions", "-json", ServoraRootModule)
	cmd.Dir = rootDir
	cmd.Env = project.SetEnv(os.Environ(), "GOWORK", "off")
	raw, err := cmd.Output()
	if err != nil {
		return nil, output.UnavailableError("query available servora versions from Go proxy", err)
	}
	var meta struct {
		Version  string   `json:"Version"`
		Versions []string `json:"Versions"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, output.InternalError("parse go list version metadata", err)
	}
	versions := slices.Clone(meta.Versions)
	if len(versions) == 0 && meta.Version != "" {
		versions = []string{meta.Version}
	}
	semver.Sort(versions)
	slices.Reverse(versions)
	return versions, nil
}

// ResolveLatestWebVersion fetches the latest npm version of @servora/proto-utils.
func ResolveLatestWebVersion(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.npmjs.org/%40servora%2Fproto-utils/latest", nil)
	if err != nil {
		return "", output.InternalError("build npm registry request", err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", output.UnavailableError("query @servora/proto-utils latest version from npm registry", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", output.UnavailableError(fmt.Sprintf("npm registry returned HTTP %d for %s", resp.StatusCode, WebProtoUtilsPkg), nil)
	}
	var payload struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", output.InternalError("parse npm registry response", err)
	}
	if strings.TrimSpace(payload.Version) == "" {
		return "", output.UnavailableError("empty version returned from npm registry", nil)
	}
	return payload.Version, nil
}

// HasWebProtoUtils reports whether any workspace package.json declares @servora/proto-utils.
func HasWebProtoUtils(rootDir string) bool {
	return len(findWebPackageJSONs(rootDir)) > 0
}

// BuildPlan computes all go.mod and optional package.json upgrades without modifying disk.
func BuildPlan(ctx context.Context, opts Options) (*Result, error) {
	goModPath := filepath.Join(opts.RootDir, "go.mod")
	rawGoMod, err := os.ReadFile(goModPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, output.NotFoundError(fmt.Sprintf("go.mod not found in %s", opts.RootDir))
		}
		return nil, output.InternalError("read go.mod", err)
	}

	target := strings.TrimSpace(opts.Target)
	if target == "" || strings.EqualFold(target, "latest") {
		versions, vErr := ListAvailableVersions(ctx, opts.RootDir)
		if vErr != nil {
			return nil, vErr
		}
		if len(versions) == 0 {
			return nil, output.UnavailableError("no published servora versions found", nil)
		}
		target = versions[0]
	}
	if !semver.IsValid(target) {
		return nil, output.UsageError(fmt.Sprintf("invalid target version %q (expected vX.Y.Z)", target))
	}

	mf, err := modfile.Parse("go.mod", rawGoMod, nil)
	if err != nil {
		return nil, output.PreconditionError(fmt.Sprintf("parse go.mod: %v", err))
	}

	var goChanges []ModuleChange
	for _, req := range mf.Require {
		if req.Mod.Path == ServoraRootModule || strings.HasPrefix(req.Mod.Path, ServoraRootModule+"/") {
			if req.Mod.Version == target {
				continue
			}
			goChanges = append(goChanges, ModuleChange{
				Module:     req.Mod.Path,
				OldVersion: req.Mod.Version,
				NewVersion: target,
			})
			if err := mf.AddRequire(req.Mod.Path, target); err != nil {
				return nil, output.InternalError(fmt.Sprintf("update require %s", req.Mod.Path), err)
			}
		}
	}

	plan := workspacewrite.Plan{RootDir: opts.RootDir}
	if len(goChanges) > 0 {
		mf.Cleanup()
		formatted, fErr := mf.Format()
		if fErr != nil {
			return nil, output.InternalError("format updated go.mod", fErr)
		}
		plan.Ops = append(plan.Ops, workspacewrite.Op{
			Path:           "go.mod",
			Kind:           workspacewrite.OpUpdate,
			Content:        formatted,
			ExpectedSHA256: workspacewrite.SHA256Hex(rawGoMod),
		})
	}

	var webChanges []WebChange
	if opts.Web {
		pkgFiles := findWebPackageJSONs(opts.RootDir)
		if len(pkgFiles) > 0 {
			webVer := strings.TrimSpace(opts.WebVersion)
			if webVer == "" {
				resolved, wErr := ResolveLatestWebVersion(ctx)
				if wErr != nil {
					return nil, wErr
				}
				webVer = "^" + strings.TrimPrefix(resolved, "v")
			}
			for _, rel := range pkgFiles {
				full := filepath.Join(opts.RootDir, filepath.FromSlash(rel))
				rawPkg, rErr := os.ReadFile(full)
				if rErr != nil {
					return nil, output.InternalError(fmt.Sprintf("read %s", rel), rErr)
				}
				updated, oldVer, changed, uErr := updatePackageJSONDep(rawPkg, WebProtoUtilsPkg, webVer)
				if uErr != nil {
					return nil, output.InternalError(fmt.Sprintf("update %s", rel), uErr)
				}
				if changed {
					webChanges = append(webChanges, WebChange{
						File:       rel,
						Package:    WebProtoUtilsPkg,
						OldVersion: oldVer,
						NewVersion: webVer,
					})
					plan.Ops = append(plan.Ops, workspacewrite.Op{
						Path:           rel,
						Kind:           workspacewrite.OpUpdate,
						Content:        updated,
						ExpectedSHA256: workspacewrite.SHA256Hex(rawPkg),
					})
				}
			}
		}
	}

	return &Result{
		TargetVersion: target,
		DryRun:        opts.DryRun,
		GoChanges:     goChanges,
		WebChanges:    webChanges,
		Plan:          plan,
	}, nil
}

// Apply writes the upgrade plan atomically and runs go mod tidy when Go modules changed.
func Apply(ctx context.Context, res *Result, skipTidy bool) error {
	if res.DryRun || len(res.Plan.Ops) == 0 {
		return nil
	}
	if err := workspacewrite.Apply(res.Plan); err != nil {
		return err
	}
	if !skipTidy && len(res.GoChanges) > 0 {
		cmd := exec.CommandContext(ctx, "go", "mod", "tidy")
		cmd.Dir = res.Plan.RootDir
		cmd.Env = project.SetEnv(os.Environ(), "GOWORK", "off")
		if out, err := cmd.CombinedOutput(); err != nil {
			return output.InternalError(fmt.Sprintf("go mod tidy failed after upgrade: %s", strings.TrimSpace(string(out))), err)
		}
	}
	return nil
}

func findWebPackageJSONs(rootDir string) []string {
	candidates := []string{
		"api/gen/package.json",
		"web/package.json",
	}
	if entries, err := os.ReadDir(filepath.Join(rootDir, "app")); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				candidates = append(candidates, filepath.ToSlash(filepath.Join("app", entry.Name(), "web", "package.json")))
			}
		}
	}

	var matched []string
	for _, rel := range candidates {
		raw, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		if strings.Contains(string(raw), `"`+WebProtoUtilsPkg+`"`) {
			matched = append(matched, rel)
		}
	}
	slices.Sort(matched)
	return matched
}

func updatePackageJSONDep(raw []byte, pkgName, newRange string) ([]byte, string, bool, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, "", false, err
	}
	oldVer := ""
	changed := false
	for _, section := range []string{"dependencies", "devDependencies"} {
		deps, ok := doc[section].(map[string]any)
		if !ok {
			continue
		}
		if cur, exists := deps[pkgName].(string); exists {
			oldVer = cur
			if cur != newRange {
				deps[pkgName] = newRange
				changed = true
			}
		}
	}
	if !changed {
		return raw, oldVer, false, nil
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, oldVer, false, err
	}
	out = append(out, '\n')
	return out, oldVer, true, nil
}
