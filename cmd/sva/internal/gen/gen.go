// Package gen implements pure-Go cross-platform code generation and drift checking without justfile scripts.
package gen

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
)

const bootstrapGoPBTemplate = `{"version":"v2","plugins":[{"local":["go","tool","protoc-gen-go"],"out":"api/gen/go","opt":"paths=source_relative"}]}`

// Options configures sva gen execution.
type Options struct {
	RootDir    string
	Proto      bool
	Conf       bool
	OpenAPI    bool
	GoGenerate bool
	Wire       bool
	Fresh      bool
	Check      bool
	LogWriter  io.Writer
}

// StepResult records one executed or skipped generation step.
type StepResult struct {
	Step   string `json:"step" yaml:"step"`
	Target string `json:"target,omitempty" yaml:"target,omitempty"`
	Status string `json:"status" yaml:"status"`
	Detail string `json:"detail,omitempty" yaml:"detail,omitempty"`
}

// Report summarizes all generation steps and optional drift check findings.
type Report struct {
	Layout     project.LayoutKind `json:"layout" yaml:"layout"`
	Steps      []StepResult       `json:"steps" yaml:"steps"`
	DriftFiles []string           `json:"drift_files,omitempty" yaml:"drift_files,omitempty"`
}

// Run executes Servora code generation directly via buf and go without invoking just.
func Run(ctx context.Context, opts Options) (*Report, error) {
	absRoot, err := filepath.Abs(opts.RootDir)
	if err != nil {
		return nil, output.InternalError("resolve project root", err)
	}

	services, layout, err := project.DiscoverServices(absRoot)
	if err != nil {
		return nil, err
	}

	runAll := !opts.Proto && !opts.Conf && !opts.OpenAPI && !opts.GoGenerate && !opts.Wire
	doProto := runAll || opts.Proto
	doConf := runAll || opts.Conf
	doOpenAPI := runAll || opts.OpenAPI
	doGoGen := runAll || opts.GoGenerate
	doWire := runAll || opts.Wire

	env := project.SetEnv(os.Environ(), "GOWORK", "off")

	report := &Report{Layout: layout}
	protoDir := filepath.Join(absRoot, "proto")
	hasPublicProtos := hasFilesWithSuffix(protoDir, ".proto")

	if opts.Fresh {
		if err := cleanGenerated(absRoot, services); err != nil {
			return nil, err
		}
		report.Steps = append(report.Steps, StepResult{Step: "fresh-clean", Status: "ok"})
		if hasPublicProtos {
			if err := runCmd(ctx, absRoot, env, opts.LogWriter, "buf", "generate", "proto", "--template", bootstrapGoPBTemplate); err != nil {
				return nil, err
			}
			report.Steps = append(report.Steps, StepResult{Step: "fresh-bootstrap-pb", Target: "proto", Status: "ok"})
		}
	}

	if doProto {
		if !hasPublicProtos {
			report.Steps = append(report.Steps, StepResult{Step: "proto", Status: "skipped", Detail: "no .proto files under proto/"})
		} else {
			if project.FileExists(filepath.Join(absRoot, "buf.go.gen.yaml")) {
				if err := runCmd(ctx, absRoot, env, opts.LogWriter, "buf", "generate", "proto", "--template", "buf.go.gen.yaml"); err != nil {
					return nil, err
				}
				report.Steps = append(report.Steps, StepResult{Step: "proto-go", Target: "proto", Status: "ok"})
			}
			if project.FileExists(filepath.Join(absRoot, "buf.typescript.gen.yaml")) {
				if err := runCmd(ctx, absRoot, env, opts.LogWriter, "buf", "generate", "proto", "--template", "buf.typescript.gen.yaml"); err != nil {
					return nil, err
				}
				report.Steps = append(report.Steps, StepResult{Step: "proto-ts", Target: "proto", Status: "ok"})
			}
		}
	}

	if doConf {
		confTpl := filepath.Join(absRoot, "buf.conf.gen.yaml")
		if !project.FileExists(confTpl) {
			report.Steps = append(report.Steps, StepResult{Step: "conf", Status: "skipped", Detail: "buf.conf.gen.yaml not found"})
		} else {
			for _, svc := range services {
				if !hasFilesWithSuffix(svc.ConfDir, ".proto") {
					report.Steps = append(report.Steps, StepResult{Step: "conf", Target: svc.Name, Status: "skipped", Detail: "no internal/conf/*.proto"})
					continue
				}
				relConf, err := filepath.Rel(absRoot, svc.ConfDir)
				if err != nil {
					return nil, output.InternalError("compute conf rel path", err)
				}
				relConf = filepath.ToSlash(relConf)
				if err := runCmd(ctx, absRoot, env, opts.LogWriter, "buf", "generate", relConf, "--template", "buf.conf.gen.yaml", "-o", relConf); err != nil {
					return nil, err
				}
				report.Steps = append(report.Steps, StepResult{Step: "conf", Target: svc.Name, Status: "ok"})
			}
		}
	}

	if doOpenAPI {
		openAPITpl := filepath.Join(absRoot, "buf.openapi.gen.yaml")
		if !project.FileExists(openAPITpl) {
			report.Steps = append(report.Steps, StepResult{Step: "openapi", Status: "skipped", Detail: "buf.openapi.gen.yaml not found"})
		} else if layout == project.LayoutMonolith {
			if hasProtoService(protoDir) {
				if err := runCmd(ctx, absRoot, env, opts.LogWriter, "buf", "generate", "proto", "--template", "buf.openapi.gen.yaml", "-o", "."); err != nil {
					return nil, err
				}
				report.Steps = append(report.Steps, StepResult{Step: "openapi", Target: ".", Status: "ok"})
			} else {
				report.Steps = append(report.Steps, StepResult{Step: "openapi", Target: ".", Status: "skipped", Detail: "no public proto service"})
			}
		} else {
			for _, svc := range services {
				matchedDir := matchMicroServiceProtoDir(absRoot, svc.Name)
				if matchedDir == "" {
					report.Steps = append(report.Steps, StepResult{Step: "openapi", Target: svc.Name, Status: "skipped", Detail: "no matching public proto service"})
					continue
				}
				if err := runCmd(ctx, absRoot, env, opts.LogWriter, "buf", "generate", "proto", "--template", "buf.openapi.gen.yaml", "--path", matchedDir, "-o", svc.RelDir); err != nil {
					return nil, err
				}
				report.Steps = append(report.Steps, StepResult{Step: "openapi", Target: svc.Name, Status: "ok"})
			}
		}
	}

	if doGoGen {
		pkgDirs, err := scanGoGenerateDirs(absRoot)
		if err != nil {
			return nil, err
		}
		if len(pkgDirs) == 0 {
			report.Steps = append(report.Steps, StepResult{Step: "go-generate", Status: "skipped", Detail: "no //go:generate directives"})
		} else {
			for _, relDir := range pkgDirs {
				targetDir := filepath.Join(absRoot, filepath.FromSlash(relDir))
				if err := runCmd(ctx, targetDir, env, opts.LogWriter, "go", "generate", "."); err != nil {
					return nil, err
				}
				report.Steps = append(report.Steps, StepResult{Step: "go-generate", Target: relDir, Status: "ok"})
			}
		}
	}

	if doWire {
		for _, svc := range services {
			if !hasWireInject(svc.CmdDir) {
				report.Steps = append(report.Steps, StepResult{Step: "wire", Target: svc.Name, Status: "skipped", Detail: "no wireinject file"})
				continue
			}
			if err := runCmd(ctx, svc.Dir, env, opts.LogWriter, "go", "tool", "wire", "./cmd/server"); err != nil {
				return nil, err
			}
			report.Steps = append(report.Steps, StepResult{Step: "wire", Target: svc.Name, Status: "ok"})
		}
	}

	if opts.Check {
		drift, err := checkGitDrift(ctx, absRoot, services)
		if err != nil {
			return nil, err
		}
		report.DriftFiles = drift
		if len(drift) > 0 {
			return report, output.PreconditionError(
				fmt.Sprintf("generated files are out of date (%d file(s)): %s", len(drift), strings.Join(drift, ", ")),
			)
		}
		report.Steps = append(report.Steps, StepResult{Step: "gen-check", Status: "ok"})
	}

	return report, nil
}

func cleanGenerated(absRoot string, services []project.ServiceInfo) error {
	targets := []string{
		filepath.Join(absRoot, "api", "gen", "go"),
		filepath.Join(absRoot, "api", "gen", "ts"),
	}
	for _, svc := range services {
		targets = append(targets,
			filepath.Join(svc.ConfDir, "gen"),
			filepath.Join(svc.Dir, "internal", "assets", "openapi.yaml"),
		)
	}
	for _, p := range targets {
		if err := os.RemoveAll(p); err != nil {
			return output.InternalError(fmt.Sprintf("clean generated path %s", p), err)
		}
	}
	return nil
}

func matchMicroServiceProtoDir(absRoot, svcName string) string {
	candidates := []string{
		filepath.ToSlash(filepath.Join("proto", "app", svcName)),
		filepath.ToSlash(filepath.Join("proto", svcName)),
	}
	for _, rel := range candidates {
		full := filepath.Join(absRoot, filepath.FromSlash(rel))
		if hasProtoService(full) {
			return rel
		}
	}
	return ""
}

func hasProtoService(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".proto") {
			return nil
		}
		f, oErr := os.Open(path)
		if oErr != nil {
			return nil
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "service ") {
				found = true
				return fs.SkipAll
			}
		}
		return nil
	})
	return found
}

func scanGoGenerateDirs(absRoot string) ([]string, error) {
	skipDirs := map[string]struct{}{
		".git":         {},
		"node_modules": {},
		"dist":         {},
		"vendor":       {},
		"bin":          {},
		"tmp":          {},
		"gen":          {},
	}

	seen := make(map[string]struct{})
	err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != absRoot {
				if _, skip := skipDirs[d.Name()]; skip {
					return filepath.SkipDir
				}
				rel, _ := filepath.Rel(absRoot, path)
				if filepath.ToSlash(rel) == "api/gen" {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") || d.Name() == "wire_gen.go" {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "//go:generate ") {
				relDir, relErr := filepath.Rel(absRoot, filepath.Dir(path))
				if relErr == nil {
					seen[filepath.ToSlash(relDir)] = struct{}{}
				}
				break
			}
		}
		return sc.Err()
	})
	if err != nil {
		return nil, output.InternalError("scan //go:generate directives", err)
	}

	dirs := make([]string, 0, len(seen))
	for dir := range seen {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	return dirs, nil
}

func hasWireInject(cmdDir string) bool {
	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(cmdDir, entry.Name()))
		if err != nil {
			continue
		}
		if strings.Contains(string(raw), "//go:build wireinject") || strings.Contains(string(raw), "// +build wireinject") {
			return true
		}
	}
	return false
}

func checkGitDrift(ctx context.Context, absRoot string, services []project.ServiceInfo) ([]string, error) {
	if _, err := os.Stat(filepath.Join(absRoot, ".git")); err != nil {
		return nil, output.PreconditionError("sva gen --check requires a git repository (run git init && git add . first)")
	}
	candidates := []string{"api/gen/go", "api/gen/ts"}
	for _, svc := range services {
		relPrefix := svc.RelDir
		joinRel := func(sub string) string {
			if relPrefix == "." {
				return sub
			}
			return relPrefix + "/" + sub
		}
		candidates = append(candidates,
			joinRel("internal/conf/gen"),
			joinRel("internal/assets/openapi.yaml"),
			joinRel("cmd/server/wire_gen.go"),
		)
	}

	existing := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		if _, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(rel))); err == nil {
			existing = append(existing, rel)
		}
	}
	if len(existing) == 0 {
		return nil, nil
	}

	seen := make(map[string]struct{})
	diffArgs := append([]string{"diff", "--name-only", "--"}, existing...)
	diffOut, err := execGit(ctx, absRoot, diffArgs...)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(diffOut, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			seen[trimmed] = struct{}{}
		}
	}

	untrackedArgs := append([]string{"ls-files", "--others", "--exclude-standard", "--"}, existing...)
	untrackedOut, err := execGit(ctx, absRoot, untrackedArgs...)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(untrackedOut, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			seen[trimmed] = struct{}{}
		}
	}

	files := make([]string, 0, len(seen))
	for f := range seen {
		files = append(files, f)
	}
	slices.Sort(files)
	return files, nil
}

func execGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return "", output.UnavailableError(fmt.Sprintf("git %s failed: %s", strings.Join(args, " "), strings.TrimSpace(errBuf.String())), err)
	}
	return out.String(), nil
}

func runCmd(ctx context.Context, dir string, env []string, logWriter io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var errBuf bytes.Buffer
	if logWriter != nil {
		cmd.Stdout = io.MultiWriter(logWriter, &errBuf)
		cmd.Stderr = io.MultiWriter(logWriter, &errBuf)
	} else {
		cmd.Stdout = &errBuf
		cmd.Stderr = &errBuf
	}
	if err := cmd.Run(); err != nil {
		if _, lookErr := exec.LookPath(name); lookErr != nil {
			return output.UnavailableError(fmt.Sprintf("required tool %q not found in PATH", name), err)
		}
		detail := strings.TrimSpace(errBuf.String())
		if detail != "" {
			return output.InternalError(fmt.Sprintf("%s %s failed:\n%s", name, strings.Join(args, " "), detail), err)
		}
		return output.InternalError(fmt.Sprintf("%s %s failed: %v", name, strings.Join(args, " "), err), err)
	}
	return nil
}

func hasFilesWithSuffix(dir, suffix string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), suffix) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}
