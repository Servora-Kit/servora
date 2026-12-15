// Package project discovers Servora workspace layout, Go module metadata, services, and configured ports.
package project

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/modfile"
)

// LayoutKind identifies a Servora repository directory convention without custom YAML manifests.
type LayoutKind string

const (
	LayoutMonolith LayoutKind = "monolith"
	LayoutMicro    LayoutKind = "micro"
)

// ServiceInfo describes one runnable backend service unit inside a workspace.
type ServiceInfo struct {
	Name     string `json:"name" yaml:"name"`
	Dir      string `json:"dir" yaml:"dir"`
	RelDir   string `json:"rel_dir" yaml:"rel_dir"`
	CmdDir   string `json:"cmd_dir" yaml:"cmd_dir"`
	ConfDir  string `json:"conf_dir" yaml:"conf_dir"`
	HTTPPort int    `json:"http_port,omitempty" yaml:"http_port,omitempty"`
	GRPCPort int    `json:"grpc_port,omitempty" yaml:"grpc_port,omitempty"`
}

// DetectLayout classifies rootDir purely from Go source directory layout (zero justfile dependency).
func DetectLayout(rootDir string) (LayoutKind, error) {
	hasRootCmdServer := DirExists(filepath.Join(rootDir, "cmd", "server"))
	hasRootInternal := DirExists(filepath.Join(rootDir, "internal"))
	hasAppDir := DirExists(filepath.Join(rootDir, "app"))

	if hasAppDir && (hasMicroServices(rootDir) || !hasRootCmdServer) {
		return LayoutMicro, nil
	}
	if hasRootCmdServer && hasRootInternal {
		return LayoutMonolith, nil
	}
	return "", output.PreconditionError(
		fmt.Sprintf("cannot detect Servora project layout in %s (expected monolith cmd/server + internal or micro app/)", rootDir),
	)
}

// ReadModulePath reads the Go module path declared in rootDir/go.mod.
func ReadModulePath(rootDir string) (string, error) {
	goModPath := filepath.Join(rootDir, "go.mod")
	raw, err := os.ReadFile(goModPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", output.NotFoundError(fmt.Sprintf("go.mod not found in %s", rootDir))
		}
		return "", output.InternalError("read go.mod", err)
	}
	mf, err := modfile.ParseLax(goModPath, raw, nil)
	if err != nil || mf.Module == nil || strings.TrimSpace(mf.Module.Mod.Path) == "" {
		return "", output.PreconditionError(fmt.Sprintf("invalid module declaration in %s", goModPath))
	}
	return mf.Module.Mod.Path, nil
}

// DiscoverServices lists all backend service directories in deterministic order.
func DiscoverServices(rootDir string) ([]ServiceInfo, LayoutKind, error) {
	layout, err := DetectLayout(rootDir)
	if err != nil {
		return nil, "", err
	}

	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, "", output.InternalError("resolve root dir", err)
	}

	if layout == LayoutMonolith {
		name := filepath.Base(absRoot)
		if mod, mErr := ReadModulePath(absRoot); mErr == nil {
			parts := strings.Split(mod, "/")
			if last := parts[len(parts)-1]; last != "" {
				name = last
			}
		}
		httpPort, grpcPort := scanServicePorts(absRoot)
		return []ServiceInfo{{
			Name:     name,
			Dir:      absRoot,
			RelDir:   ".",
			CmdDir:   filepath.Join(absRoot, "cmd", "server"),
			ConfDir:  filepath.Join(absRoot, "internal", "conf"),
			HTTPPort: httpPort,
			GRPCPort: grpcPort,
		}}, layout, nil
	}

	appDir := filepath.Join(absRoot, "app")
	entries, err := os.ReadDir(appDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, layout, nil
		}
		return nil, "", output.InternalError("read app directory", err)
	}

	services := make([]ServiceInfo, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		svcDir := filepath.Join(appDir, entry.Name(), "service")
		if !DirExists(svcDir) {
			continue
		}
		httpPort, grpcPort := scanServicePorts(svcDir)
		services = append(services, ServiceInfo{
			Name:     entry.Name(),
			Dir:      svcDir,
			RelDir:   filepath.ToSlash(filepath.Join("app", entry.Name(), "service")),
			CmdDir:   filepath.Join(svcDir, "cmd", "server"),
			ConfDir:  filepath.Join(svcDir, "internal", "conf"),
			HTTPPort: httpPort,
			GRPCPort: grpcPort,
		})
	}
	slices.SortFunc(services, func(a, b ServiceInfo) int {
		return strings.Compare(a.Name, b.Name)
	})
	return services, layout, nil
}

// ResolveServices selects target services by short name, relative path, or --all.
func ResolveServices(rootDir string, selectors []string, all bool) ([]ServiceInfo, LayoutKind, error) {
	services, layout, err := DiscoverServices(rootDir)
	if err != nil {
		return nil, "", err
	}
	if len(services) == 0 {
		return nil, layout, nil
	}
	if all || (len(selectors) == 0 && (layout == LayoutMonolith || len(services) == 1)) {
		return services, layout, nil
	}
	if len(selectors) == 0 {
		return nil, layout, nil
	}

	byName := make(map[string]ServiceInfo, len(services))
	byRel := make(map[string]ServiceInfo, len(services))
	for _, svc := range services {
		byName[svc.Name] = svc
		byRel[filepath.Clean(svc.RelDir)] = svc
	}

	selected := make([]ServiceInfo, 0, len(selectors))
	seen := make(map[string]struct{}, len(selectors))
	for _, raw := range selectors {
		clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(raw)))
		clean = strings.TrimPrefix(clean, "./")
		svc, ok := byName[clean]
		if !ok {
			svc, ok = byRel[clean]
		}
		if !ok {
			return nil, layout, output.NotFoundError(fmt.Sprintf("service %q not found in workspace", raw))
		}
		if _, dup := seen[svc.Name]; !dup {
			seen[svc.Name] = struct{}{}
			selected = append(selected, svc)
		}
	}
	return selected, layout, nil
}

// SuggestNextPorts picks the first unused HTTP/gRPC port pair starting from 8000/9000 in +10 steps.
func SuggestNextPorts(services []ServiceInfo) (httpPort, grpcPort int) {
	used := make(map[int]struct{}, len(services)*2)
	for _, svc := range services {
		if svc.HTTPPort > 0 {
			used[svc.HTTPPort] = struct{}{}
		}
		if svc.GRPCPort > 0 {
			used[svc.GRPCPort] = struct{}{}
		}
	}

	httpPort = 8000
	grpcPort = 9000
	for {
		_, hUsed := used[httpPort]
		_, gUsed := used[grpcPort]
		if !hUsed && !gUsed {
			return httpPort, grpcPort
		}
		httpPort += 10
		grpcPort += 10
	}
}

func hasMicroServices(rootDir string) bool {
	entries, err := os.ReadDir(filepath.Join(rootDir, "app"))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() && DirExists(filepath.Join(rootDir, "app", entry.Name(), "service")) {
			return true
		}
	}
	return false
}

func scanServicePorts(serviceDir string) (httpPort, grpcPort int) {
	cfgPath := filepath.Join(serviceDir, "configs", "bootstrap.yaml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return 0, 0
	}
	var doc struct {
		Server struct {
			HTTP struct {
				Listen struct {
					Addr string `yaml:"addr"`
				} `yaml:"listen"`
			} `yaml:"http"`
			GRPC struct {
				Listen struct {
					Addr string `yaml:"addr"`
				} `yaml:"listen"`
			} `yaml:"grpc"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return 0, 0
	}
	return extractPort(doc.Server.HTTP.Listen.Addr), extractPort(doc.Server.GRPC.Listen.Addr)
}

func extractPort(addr string) int {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return 0
	}
	// Unwrap ${ENV:default} placeholder if present.
	if strings.HasPrefix(addr, "${") && strings.HasSuffix(addr, "}") {
		if idx := strings.Index(addr, ":"); idx >= 0 {
			addr = addr[idx+1 : len(addr)-1]
		}
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		if strings.HasPrefix(addr, ":") {
			portStr = strings.TrimPrefix(addr, ":")
		} else {
			return 0
		}
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 {
		return 0
	}
	return p
}

// DirExists reports whether path exists and is a directory.
func DirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// FileExists reports whether path exists and is a regular file.
func FileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// SetEnv returns a copy of env with key set to value (replacing any existing entry).
func SetEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}
