package scaffold_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Servora-Kit/servora/cmd/sva/internal/gen"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/runner"
	"github.com/Servora-Kit/servora/cmd/sva/internal/scaffold"
	"github.com/stretchr/testify/require"
)

func TestBuildAndApplyAddService(t *testing.T) {
	t.Parallel()

	t.Run("micro_adds_clean_service_and_updates_buf_yaml", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/shop\n\ngo 1.27.3\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(root, "buf.yaml"), []byte("version: v2\nmodules:\n  - path: proto\n  - path: app/todo/service/internal/conf\n"), 0o644))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "app", "todo", "service", "configs"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "app", "todo", "service", "configs", "bootstrap.yaml"), []byte("server:\n  http:\n    listen:\n      addr: :8000\n  grpc:\n    listen:\n      addr: :9000\n"), 0o644))

		res, err := scaffold.BuildAddServicePlan(scaffold.AddServiceOptions{
			RootDir: root,
			Name:    "order",
		})
		require.NoError(t, err)
		require.Equal(t, "order", res.Service)
		require.Equal(t, "app/order/service", res.RelDir)
		require.Equal(t, 8010, res.HTTPPort)
		require.Equal(t, 9010, res.GRPCPort)

		require.NoError(t, scaffold.ApplyAddServicePlan(res))

		// Verify generated files and absence of web/, sub-justfile, .gitkeep.
		require.FileExists(t, filepath.Join(root, "app", "order", "service", "cmd", "server", "main.go"))
		require.FileExists(t, filepath.Join(root, "app", "order", "service", "configs", "bootstrap.yaml"))
		require.FileExists(t, filepath.Join(root, "app", "order", "service", "internal", "conf", "order.proto"))
		require.NoDirExists(t, filepath.Join(root, "app", "order", "web"))
		require.NoFileExists(t, filepath.Join(root, "app", "order", "justfile"))
		assertNoGitkeep(t, root)

		bufRaw, err := os.ReadFile(filepath.Join(root, "buf.yaml"))
		require.NoError(t, err)
		require.Contains(t, string(bufRaw), "app/order/service/internal/conf")

		bootRaw, err := os.ReadFile(filepath.Join(root, "app", "order", "service", "configs", "bootstrap.yaml"))
		require.NoError(t, err)
		require.Contains(t, string(bootRaw), ":8010")
		require.Contains(t, string(bootRaw), ":9010")

		// Duplicate service returns ExitConflict (6).
		_, err = scaffold.BuildAddServicePlan(scaffold.AddServiceOptions{
			RootDir: root,
			Name:    "order",
		})
		require.Error(t, err)
		require.Equal(t, output.ExitConflict, output.ExitCodeOf(err))
	})

	t.Run("monolith_returns_precondition_error", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/mono\n\ngo 1.27.3\n"), 0o644))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "cmd", "server"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "internal", "service"), 0o755))

		_, err := scaffold.BuildAddServicePlan(scaffold.AddServiceOptions{
			RootDir: root,
			Name:    "order",
		})
		require.Error(t, err)
		require.Equal(t, output.ExitPrecondition, output.ExitCodeOf(err))
	})
}

func TestBuildNewPlan_NonEmptyTargetConflict(t *testing.T) {
	t.Parallel()

	target := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(target, "README.md"), []byte("existing"), 0o644))

	_, err := scaffold.BuildNewPlan(context.Background(), scaffold.NewOptions{
		Name:      "demo",
		TargetDir: target,
		Layout:    project.LayoutMonolith,
	})
	require.Error(t, err)
	require.Equal(t, output.ExitConflict, output.ExitCodeOf(err))
}

func TestNewFromLocalTemplates_MonolithDefaultAndClean(t *testing.T) {
	tplDir := findSiblingTemplate(t, "sva-layout-monolith")

	t.Run("default_fullstack_rewrites_and_builds", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "acme-shop")
		res, err := scaffold.BuildNewPlan(context.Background(), scaffold.NewOptions{
			Name:      "acme-shop",
			TargetDir: target,
			Layout:    project.LayoutMonolith,
			Repo:      tplDir,
			Module:    "github.com/acme/acme-shop",
		})
		require.NoError(t, err)
		require.Equal(t, "@acme-shop/api", res.APIPackage)
		require.NoError(t, scaffold.ApplyNewPlan(res))
		assertNoGitkeep(t, target)

		goMod, err := os.ReadFile(filepath.Join(target, "go.mod"))
		require.NoError(t, err)
		require.Contains(t, string(goMod), "module github.com/acme/acme-shop")
		require.NotContains(t, string(goMod), "sva-layout-monolith")

		apiPkg, err := os.ReadFile(filepath.Join(target, "api", "gen", "package.json"))
		require.NoError(t, err)
		require.Contains(t, string(apiPkg), `"name": "@acme-shop/api"`)

		_, err = gen.Run(context.Background(), gen.Options{RootDir: target})
		require.NoError(t, err)

		buildAllServices(t, target, 1)

		cmd := exec.Command("go", "test", "-count=1", "./...")
		cmd.Dir = target
		cmd.Env = project.SetEnv(os.Environ(), "GOWORK", "off")
		out, err := cmd.CombinedOutput()
		require.NoErrorf(t, err, "go test failed: %s", string(out))
	})

	t.Run("clean_strips_todo_and_builds", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "clean-mono")
		res, err := scaffold.BuildNewPlan(context.Background(), scaffold.NewOptions{
			Name:      "clean-mono",
			TargetDir: target,
			Layout:    project.LayoutMonolith,
			Repo:      tplDir,
			Module:    "github.com/acme/clean-mono",
			Clean:     true,
		})
		require.NoError(t, err)
		require.NoError(t, scaffold.ApplyNewPlan(res))
		assertNoGitkeep(t, target)

		// Verify zero todo residue in source trees.
		require.NoFileExists(t, filepath.Join(target, "proto", "todo", "v1", "todo.proto"))
		require.NoFileExists(t, filepath.Join(target, "internal", "service", "todo.go"))
		require.NoFileExists(t, filepath.Join(target, "internal", "biz", "todo.go"))
		require.NoFileExists(t, filepath.Join(target, "internal", "data", "todo.go"))
		require.NoFileExists(t, filepath.Join(target, "web", "src", "api.ts"))
		require.DirExists(t, filepath.Join(target, "proto"))

		appTSX, err := os.ReadFile(filepath.Join(target, "web", "src", "App.tsx"))
		require.NoError(t, err)
		require.NotContains(t, strings.ToLower(string(appTSX)), "todo")

		_, err = gen.Run(context.Background(), gen.Options{RootDir: target})
		require.NoError(t, err)

		buildAllServices(t, target, 1)
	})
}

func TestNewFromLocalTemplates_MicroCleanAndAddService(t *testing.T) {
	tplDir := findSiblingTemplate(t, "sva-layout-micro")

	target := filepath.Join(t.TempDir(), "acme-cloud")
	res, err := scaffold.BuildNewPlan(context.Background(), scaffold.NewOptions{
		Name:      "acme-cloud",
		TargetDir: target,
		Layout:    project.LayoutMicro,
		Repo:      tplDir,
		Module:    "github.com/acme/acme-cloud",
		Clean:     true,
	})
	require.NoError(t, err)
	require.NoError(t, scaffold.ApplyNewPlan(res))
	assertNoGitkeep(t, target)

	require.DirExists(t, filepath.Join(target, "app"))
	require.DirExists(t, filepath.Join(target, "proto"))
	require.NoDirExists(t, filepath.Join(target, "app", "todo"))

	bufRaw, err := os.ReadFile(filepath.Join(target, "buf.yaml"))
	require.NoError(t, err)
	require.NotContains(t, string(bufRaw), "app/todo")

	// Add two services and verify automatic non-conflicting port assignment + full gen + build.
	orderRes, err := scaffold.BuildAddServicePlan(scaffold.AddServiceOptions{
		RootDir: target,
		Name:    "order",
	})
	require.NoError(t, err)
	require.Equal(t, 8000, orderRes.HTTPPort)
	require.Equal(t, 9000, orderRes.GRPCPort)
	require.NoError(t, scaffold.ApplyAddServicePlan(orderRes))

	billingRes, err := scaffold.BuildAddServicePlan(scaffold.AddServiceOptions{
		RootDir: target,
		Name:    "billing",
	})
	require.NoError(t, err)
	require.Equal(t, 8010, billingRes.HTTPPort)
	require.Equal(t, 9010, billingRes.GRPCPort)
	require.NoError(t, scaffold.ApplyAddServicePlan(billingRes))

	_, err = gen.Run(context.Background(), gen.Options{RootDir: target})
	require.NoError(t, err)

	buildAllServices(t, target, 2)
}

func buildAllServices(t *testing.T, root string, wantCount int) {
	t.Helper()
	services, _, err := project.DiscoverServices(root)
	require.NoError(t, err)
	require.Len(t, services, wantCount)
	for _, svc := range services {
		res, err := runner.CompileService(context.Background(), runner.BuildOptions{
			RootDir:    root,
			Service:    svc,
			CGOEnabled: "0",
			GOWORKOff:  true,
		})
		require.NoError(t, err)
		require.FileExists(t, res.Binary)
	}
}

func findSiblingTemplate(t *testing.T, name string) string {
	t.Helper()
	// internal/scaffold -> cmd/sva -> servora -> servora-kit/<name>
	candidate, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", name))
	if err != nil || !project.DirExists(candidate) {
		t.Skipf("sibling template repository %s not present locally", name)
	}
	return candidate
}

func assertNoGitkeep(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		require.NotEqual(t, ".gitkeep", d.Name(), "unexpected .gitkeep found at %s", p)
		return nil
	})
	require.NoError(t, err)
}
