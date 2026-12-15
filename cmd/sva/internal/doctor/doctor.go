// Package doctor checks required system tools, go.mod codegen plugins (without hanging stdin plugins), and optional helpers.
package doctor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"golang.org/x/mod/modfile"
)

// Tier classifies a toolchain check item.
type Tier string

const (
	TierRequired Tier = "required"
	TierPlugin   Tier = "plugin"
	TierOptional Tier = "optional"
)

// Status describes the health of one tool check.
type Status string

const (
	StatusOK              Status = "ok"
	StatusMissing         Status = "missing"
	StatusError           Status = "error"
	StatusOptionalMissing Status = "optional_missing"
)

// Item is a single doctor check outcome.
type Item struct {
	Name    string `json:"name" yaml:"name"`
	Tier    Tier   `json:"tier" yaml:"tier"`
	Status  Status `json:"status" yaml:"status"`
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
	Path    string `json:"path,omitempty" yaml:"path,omitempty"`
	Detail  string `json:"detail,omitempty" yaml:"detail,omitempty"`
}

// Report is the aggregated result of sva doctor.
type Report struct {
	Healthy bool   `json:"healthy" yaml:"healthy"`
	Items   []Item `json:"items" yaml:"items"`
}

// Probe abstracts command lookup and invocation for deterministic testing.
type Probe struct {
	LookPath func(file string) (string, error)
	Run      func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error)
}

func defaultProbe() Probe {
	return Probe{
		LookPath: exec.LookPath,
		Run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Dir = dir
			if len(env) > 0 {
				cmd.Env = env
			}
			out, err := cmd.CombinedOutput()
			return strings.TrimSpace(string(out)), err
		},
	}
}

// Run executes three-tier environment diagnostics rooted at rootDir.
func Run(ctx context.Context, rootDir string) *Report {
	return RunWithProbe(ctx, rootDir, defaultProbe())
}

// RunWithProbe executes doctor diagnostics using a custom Probe.
func RunWithProbe(ctx context.Context, rootDir string, probe Probe) *Report {
	report := &Report{Healthy: true}

	requiredTools := []struct {
		name string
		args []string
	}{
		{name: "go", args: []string{"version"}},
		{name: "git", args: []string{"--version"}},
		{name: "buf", args: []string{"--version"}},
	}

	for _, tool := range requiredTools {
		item := checkBinary(ctx, probe, tool.name, TierRequired, tool.args...)
		if item.Status != StatusOK {
			report.Healthy = false
		}
		report.Items = append(report.Items, item)
	}

	// Tier 2: check go.mod tool declarations safely without ever executing protoc-gen-* --version.
	goModPath := filepath.Join(rootDir, "go.mod")
	if raw, err := os.ReadFile(goModPath); err == nil {
		if mf, parseErr := modfile.Parse(goModPath, raw, nil); parseErr == nil {
			env := project.SetEnv(os.Environ(), "GOWORK", "off")
			for _, tool := range mf.Tool {
				item := checkGoModTool(ctx, probe, rootDir, env, tool.Path)
				if item.Status != StatusOK {
					report.Healthy = false
				}
				report.Items = append(report.Items, item)
			}
		}
	}

	// Tier 3: optional helper tools detected from project config files (missing never fails doctor).
	optionalChecks := []struct {
		name       string
		configFile string
		args       []string
	}{
		{name: "just", configFile: "justfile", args: []string{"--version"}},
		{name: "mise", configFile: "mise.toml", args: []string{"--version"}},
		{name: "prek", configFile: "prek.toml", args: []string{"--version"}},
		{name: "node", configFile: "pnpm-workspace.yaml", args: []string{"--version"}},
		{name: "pnpm", configFile: "pnpm-workspace.yaml", args: []string{"--version"}},
	}

	for _, opt := range optionalChecks {
		if _, err := os.Stat(filepath.Join(rootDir, opt.configFile)); err != nil {
			continue
		}
		item := checkBinary(ctx, probe, opt.name, TierOptional, opt.args...)
		if item.Status == StatusMissing {
			item.Status = StatusOptionalMissing
			item.Detail = fmt.Sprintf("optional helper for %s is not installed", opt.configFile)
		}
		report.Items = append(report.Items, item)
	}

	return report
}

func checkBinary(ctx context.Context, probe Probe, name string, tier Tier, versionArgs ...string) Item {
	binPath, err := probe.LookPath(name)
	if err != nil {
		return Item{
			Name:   name,
			Tier:   tier,
			Status: StatusMissing,
			Detail: "not found in PATH",
		}
	}
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, runErr := probe.Run(tctx, "", nil, name, versionArgs...)
	if runErr != nil {
		return Item{
			Name:   name,
			Tier:   tier,
			Status: StatusError,
			Path:   binPath,
			Detail: runErr.Error(),
		}
	}
	firstLine := out
	if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	return Item{
		Name:    name,
		Tier:    tier,
		Status:  StatusOK,
		Version: strings.TrimSpace(firstLine),
		Path:    binPath,
	}
}

func checkGoModTool(ctx context.Context, probe Probe, rootDir string, env []string, toolPkg string) Item {
	shortName := toolPkg
	if idx := strings.LastIndex(toolPkg, "/"); idx >= 0 {
		shortName = toolPkg[idx+1:]
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Never pass --version to stdin-driven protoc-gen-* plugins; verify resolvable main package via go list.
	out, err := probe.Run(tctx, rootDir, env, "go", "list", "-f", "{{.Name}} {{.ImportPath}}", toolPkg)
	if err != nil {
		return Item{
			Name:   shortName,
			Tier:   TierPlugin,
			Status: StatusError,
			Detail: fmt.Sprintf("go.mod tool %s unavailable: %s", toolPkg, firstLineOf(out, err.Error())),
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(out), "main ") {
		return Item{
			Name:   shortName,
			Tier:   TierPlugin,
			Status: StatusError,
			Detail: fmt.Sprintf("go.mod tool %s is not a main package (%s)", toolPkg, out),
		}
	}
	return Item{
		Name:   shortName,
		Tier:   TierPlugin,
		Status: StatusOK,
		Path:   toolPkg,
		Detail: "go.mod tool resolved",
	}
}

func firstLineOf(out, fallback string) string {
	s := strings.TrimSpace(out)
	if s == "" {
		return fallback
	}
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return s[:idx]
	}
	return s
}
