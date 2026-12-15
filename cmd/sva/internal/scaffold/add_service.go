package scaffold

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/workspacewrite"
	"go.yaml.in/yaml/v3"
)

// AddServiceOptions configures offline backend service generation in a micro repository.
type AddServiceOptions struct {
	RootDir  string
	Name     string
	HTTPPort int
	GRPCPort int
	DryRun   bool
}

// AddServiceResult summarizes planned or created backend service files.
type AddServiceResult struct {
	Service    string                     `json:"service" yaml:"service"`
	RelDir     string                     `json:"rel_dir" yaml:"rel_dir"`
	HTTPPort   int                        `json:"http_port" yaml:"http_port"`
	GRPCPort   int                        `json:"grpc_port" yaml:"grpc_port"`
	DryRun     bool                       `json:"dry_run" yaml:"dry_run"`
	Operations []workspacewrite.OpSummary `json:"operations" yaml:"operations"`
	Plan       workspacewrite.Plan        `json:"-" yaml:"-"`
}

// BuildAddServicePlan creates a clean backend-only app/<name>/service skeleton and registers its conf module in buf.yaml.
func BuildAddServicePlan(opts AddServiceOptions) (*AddServiceResult, error) {
	services, layout, err := project.DiscoverServices(opts.RootDir)
	if err != nil {
		return nil, err
	}
	if layout != project.LayoutMicro {
		return nil, output.PreconditionError("`sva add service` is only supported in micro layout repositories")
	}

	svcName := strings.TrimSpace(opts.Name)
	if !validIdentRe.MatchString(svcName) {
		return nil, output.UsageError(fmt.Sprintf("invalid service name %q (expected lowercase alphanumeric with hyphens, starting with a letter)", opts.Name))
	}

	relServiceDir := filepath.ToSlash(filepath.Join("app", svcName, "service"))
	if project.DirExists(filepath.Join(opts.RootDir, filepath.FromSlash(relServiceDir))) {
		return nil, output.ConflictError(fmt.Sprintf("service directory already exists: %s", relServiceDir))
	}

	rootMod, err := project.ReadModulePath(opts.RootDir)
	if err != nil {
		return nil, err
	}

	suggestedHTTP, suggestedGRPC := project.SuggestNextPorts(services)
	httpPort := opts.HTTPPort
	if httpPort <= 0 {
		httpPort = suggestedHTTP
	}
	grpcPort := opts.GRPCPort
	if grpcPort <= 0 {
		grpcPort = suggestedGRPC
	}

	projectPkg := sanitizeProtoIdent(filepath.Base(rootMod))
	confPkg := fmt.Sprintf("%s.internal.%s.conf", projectPkg, strings.ReplaceAll(svcName, "-", "_"))

	rendered, err := renderCleanServiceFiles(relServiceDir, serviceTemplateData{
		ServiceName:         svcName,
		ServiceImportPrefix: rootMod + "/" + relServiceDir,
		ConfPackage:         confPkg,
		HTTPPort:            httpPort,
		GRPCPort:            grpcPort,
	})
	if err != nil {
		return nil, err
	}

	paths := make([]string, 0, len(rendered))
	for rel := range rendered {
		paths = append(paths, rel)
	}
	slices.Sort(paths)

	plan := workspacewrite.Plan{
		RootDir: opts.RootDir,
		Ops:     make([]workspacewrite.Op, 0, len(paths)+1),
	}
	for _, rel := range paths {
		plan.Ops = append(plan.Ops, workspacewrite.Op{
			Path:    rel,
			Kind:    workspacewrite.OpCreate,
			Content: rendered[rel],
			Mode:    0o644,
		})
	}

	// Idempotently register private conf module in root buf.yaml (zero justfile coupling).
	bufPath := filepath.Join(opts.RootDir, "buf.yaml")
	if rawBuf, rErr := os.ReadFile(bufPath); rErr == nil {
		confModulePath := relServiceDir + "/internal/conf"
		updatedBuf, changed, uErr := addBufModulePath(rawBuf, confModulePath)
		if uErr != nil {
			return nil, uErr
		}
		if changed {
			plan.Ops = append(plan.Ops, workspacewrite.Op{
				Path:           "buf.yaml",
				Kind:           workspacewrite.OpUpdate,
				Content:        updatedBuf,
				ExpectedSHA256: workspacewrite.SHA256Hex(rawBuf),
			})
		}
	}

	return &AddServiceResult{
		Service:    svcName,
		RelDir:     relServiceDir,
		HTTPPort:   httpPort,
		GRPCPort:   grpcPort,
		DryRun:     opts.DryRun,
		Operations: plan.Summaries(),
		Plan:       plan,
	}, nil
}

// ApplyAddServicePlan commits the planned service files atomically.
func ApplyAddServicePlan(res *AddServiceResult) error {
	if res.DryRun {
		return nil
	}
	return workspacewrite.Apply(res.Plan)
}

func addBufModulePath(raw []byte, modulePath string) ([]byte, bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, false, output.InternalError("parse buf.yaml", err)
	}
	if len(doc.Content) == 0 {
		return raw, false, nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "modules" {
			continue
		}
		seq := root.Content[i+1]
		for _, item := range seq.Content {
			if mappingFieldValue(item, "path") == modulePath {
				return raw, false, nil
			}
		}
		entry := &yaml.Node{
			Kind: yaml.MappingNode,
			Tag:  "!!map",
			Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!!str", Value: "path"},
				{Kind: yaml.ScalarNode, Tag: "!!str", Value: modulePath},
			},
		}
		seq.Content = append(seq.Content, entry)
		out, err := yaml.Marshal(&doc)
		if err != nil {
			return nil, false, output.InternalError("marshal buf.yaml", err)
		}
		return out, true, nil
	}
	return raw, false, nil
}

func sanitizeProtoIdent(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteByte('_')
		}
	}
	res := strings.Trim(b.String(), "_")
	if res == "" || (res[0] >= '0' && res[0] <= '9') {
		return "app"
	}
	return res
}
