// Package runner compiles and supervises Servora backend services with process-group cleanup and hot reload.
package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
)

// BuildOptions configures a single service compilation.
type BuildOptions struct {
	RootDir    string
	Service    project.ServiceInfo
	OutputPath string
	CGOEnabled string
	GOWORKOff  bool
	Stderr     io.Writer
}

// BuildResult records metadata for a compiled binary.
type BuildResult struct {
	Service    string `json:"service" yaml:"service"`
	Binary     string `json:"binary" yaml:"binary"`
	Version    string `json:"version" yaml:"version"`
	DurationMs int64  `json:"duration_ms" yaml:"duration_ms"`
}

// ResolveVersion derives the build version from git tags, safely falling back to "dev" on fresh repos.
func ResolveVersion(ctx context.Context, rootDir string) string {
	cmd := exec.CommandContext(ctx, "git", "describe", "--tags", "--always", "--dirty")
	cmd.Dir = rootDir
	out, err := cmd.Output()
	if err != nil {
		return "dev"
	}
	v := strings.TrimSpace(string(out))
	if v == "" {
		return "dev"
	}
	return v
}

// DefaultBinaryPath returns the default build output path for a service.
func DefaultBinaryPath(svc project.ServiceInfo, outDir string, multiTarget bool) string {
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	if outDir != "" {
		name := "server"
		if multiTarget {
			name = svc.Name
		}
		return filepath.Join(outDir, name+ext)
	}
	return filepath.Join(svc.Dir, "bin", "server"+ext)
}

// CompileService compiles svc's ./cmd/server binary with injected Version and Name ldflags.
func CompileService(ctx context.Context, opts BuildOptions) (BuildResult, error) {
	start := time.Now()
	if _, err := os.Stat(opts.Service.CmdDir); err != nil {
		return BuildResult{}, output.NotFoundError(fmt.Sprintf("cmd/server directory not found for service %q: %s", opts.Service.Name, opts.Service.CmdDir))
	}

	outPath := opts.OutputPath
	if outPath == "" {
		outPath = DefaultBinaryPath(opts.Service, "", false)
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return BuildResult{}, output.InternalError("resolve build output path", err)
	}
	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return BuildResult{}, output.InternalError("create build output directory", err)
	}

	version := ResolveVersion(ctx, opts.RootDir)
	ldflags := fmt.Sprintf("-X main.Version=%s -X main.Name=%s.service", version, opts.Service.Name)

	cmd := exec.CommandContext(ctx, "go", "build", "-ldflags", ldflags, "-o", absOut, "./cmd/server")
	cmd.Dir = opts.Service.Dir

	env := os.Environ()
	if opts.CGOEnabled != "" {
		env = project.SetEnv(env, "CGO_ENABLED", opts.CGOEnabled)
	}
	if opts.GOWORKOff {
		env = project.SetEnv(env, "GOWORK", "off")
	}
	cmd.Env = env

	var errBuf bytes.Buffer
	if opts.Stderr != nil {
		cmd.Stderr = io.MultiWriter(opts.Stderr, &errBuf)
		cmd.Stdout = opts.Stderr
	} else {
		cmd.Stderr = &errBuf
		cmd.Stdout = &errBuf
	}

	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(errBuf.String())
		if detail != "" {
			return BuildResult{}, output.InternalError(fmt.Sprintf("build service %q failed:\n%s", opts.Service.Name, detail), err)
		}
		return BuildResult{}, output.InternalError(fmt.Sprintf("build service %q failed: %v", opts.Service.Name, err), err)
	}

	return BuildResult{
		Service:    opts.Service.Name,
		Binary:     absOut,
		Version:    version,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}
