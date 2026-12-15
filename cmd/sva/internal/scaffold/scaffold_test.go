package scaffold_test

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Servora-Kit/servora/cmd/sva/internal/gen"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/runner"
	"github.com/Servora-Kit/servora/cmd/sva/internal/scaffold"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/types/descriptorpb"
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

func TestBuildNewPlan_RewritesDescriptorsImportsAndPreservesGeneratedAssets(t *testing.T) {
	t.Parallel()

	srcModule := "github.com/Servora-Kit/sva-layout-monolith"
	tplDir := t.TempDir()

	// Build a realistic FileDescriptorProto including unknown custom option bytes on MessageOptions.
	unknownExt := protowire.AppendTag(nil, 50000, protowire.VarintType)
	unknownExt = protowire.AppendVarint(unknownExt, 1)
	msgOpts := &descriptorpb.MessageOptions{}
	msgOpts.ProtoReflect().SetUnknown(unknownExt)

	origDesc := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("conf.proto"),
		Package: proto.String("monolith.internal.conf"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:    proto.String("Todo"),
				Options: msgOpts,
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("max_items"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						JsonName: proto.String("maxItems"),
					},
				},
			},
		},
		Options: &descriptorpb.FileOptions{
			GoPackage: proto.String(srcModule + "/internal/conf/gen;conf"),
		},
	}
	origBytes, err := (proto.MarshalOptions{AllowPartial: true, Deterministic: true}).Marshal(origDesc)
	require.NoError(t, err)

	var rawDescLit bytes.Buffer
	rawDescLit.WriteString(`""`)
	for _, line := range bytes.SplitAfter(origBytes, []byte{'\x0a'}) {
		rawDescLit.WriteString(" +\n\t")
		_, _ = fmt.Fprintf(&rawDescLit, "%q", line)
	}

	origTS := "// Code generated by protoc-gen-typescript-http. DO NOT EDIT.\nexport const Marker = \"" + srcModule + "\";\n"
	origOpenAPI := "openapi: 3.0.3\ninfo:\n  title: TodoService API\n"
	origWireGen := strings.Join([]string{
		"// Code generated by Wire. DO NOT EDIT.",
		"",
		"//go:build !wireinject",
		"// +build !wireinject",
		"",
		"package main",
		"",
		"import (",
		"\t\"github.com/Servora-Kit/servora/bootstrap\"",
		"\t\"" + srcModule + "/internal/biz\"",
		"\t\"" + srcModule + "/internal/conf/gen\"",
		"\t\"github.com/go-kratos/kratos/v3\"",
		")",
		"",
		"func wireApp() {}",
		"",
	}, "\n")
	origPB := fmt.Sprintf(`// Code generated by protoc-gen-go. DO NOT EDIT.
package conf

import (
	_ "%s/api/gen/go/todo/v1"
)

const file_conf_proto_rawDesc = %s
`, srcModule, rawDescLit.String())

	fixtureFiles := map[string]string{
		"go.mod":                       "module " + srcModule + "\n\ngo 1.27.3\n",
		"go.sum":                       "example.com/mod v1.0.0 h1:abc=\n",
		"internal/conf/conf.proto":     "syntax = \"proto3\";\npackage monolith.internal.conf;\noption go_package = \"" + srcModule + "/internal/conf/gen;conf\";\n",
		"internal/conf/gen/conf.pb.go": origPB,
		"cmd/server/wire_gen.go":       origWireGen,
		"cmd/server/main.go":           "package main\n\nimport _ \"" + srcModule + "/internal/conf/gen\"\n\nfunc main() {}\n",
		"api/gen/package.json":         "{\n  \"name\": \"@monolith/api\",\n  \"private\": true\n}\n",
		"api/gen/ts/todo/v1/index.ts":  origTS,
		"internal/assets/openapi.yaml": origOpenAPI,
		"web/package.json":             "{\n  \"name\": \"@monolith/web\",\n  \"dependencies\": {\n    \"@monolith/api\": \"workspace:*\"\n  }\n}\n",
		"web/src/api.ts":               "import { createApiClient } from \"@monolith/api/todo/v1\";\nexport const x = createApiClient;\n",
		"pnpm-lock.yaml":               "importers:\n  web:\n    dependencies:\n      '@monolith/api':\n        specifier: workspace:*\n",
	}
	for rel, content := range fixtureFiles {
		full := filepath.Join(tplDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}

	cases := []struct {
		name           string
		projectName    string
		targetModule   string
		wantWireImport string
	}{
		{
			name:         "short_non_domain_module",
			projectName:  "smoke-app",
			targetModule: "smoke-app",
			wantWireImport: strings.Join([]string{
				"import (",
				"\t\"github.com/Servora-Kit/servora/bootstrap\"",
				"\t\"github.com/go-kratos/kratos/v3\"",
				"\t\"smoke-app/internal/biz\"",
				"\t\"smoke-app/internal/conf/gen\"",
				")",
			}, "\n"),
		},
		{
			name:         "domain_module",
			projectName:  "acme-shop",
			targetModule: "github.com/acme/acme-shop",
			wantWireImport: strings.Join([]string{
				"import (",
				"\t\"github.com/Servora-Kit/servora/bootstrap\"",
				"\t\"github.com/acme/acme-shop/internal/biz\"",
				"\t\"github.com/acme/acme-shop/internal/conf/gen\"",
				"\t\"github.com/go-kratos/kratos/v3\"",
				")",
			}, "\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			target := filepath.Join(t.TempDir(), tc.projectName)
			res, err := scaffold.BuildNewPlan(context.Background(), scaffold.NewOptions{
				Name:      tc.projectName,
				TargetDir: target,
				Layout:    project.LayoutMonolith,
				Repo:      tplDir,
				Module:    tc.targetModule,
			})
			require.NoError(t, err)
			require.NoError(t, scaffold.ApplyNewPlan(res))

			// Verify rawDesc unmarshals cleanly, builds a valid FileDescriptor, and preserves unknown extension bytes.
			pbRaw, err := os.ReadFile(filepath.Join(target, "internal", "conf", "gen", "conf.pb.go"))
			require.NoError(t, err)
			require.Contains(t, string(pbRaw), `"`+tc.targetModule+`/api/gen/go/todo/v1"`)
			require.NotContains(t, string(pbRaw), srcModule)

			descBytes := extractRawDescFromPB(t, pbRaw, "file_conf_proto_rawDesc")
			parsedDesc := &descriptorpb.FileDescriptorProto{}
			require.NoError(t, (proto.UnmarshalOptions{AllowPartial: true}).Unmarshal(descBytes, parsedDesc))
			require.Equal(t, tc.targetModule+"/internal/conf/gen;conf", parsedDesc.GetOptions().GetGoPackage())
			require.Equal(t, unknownExt, []byte(parsedDesc.GetMessageType()[0].GetOptions().ProtoReflect().GetUnknown()))
			fd, err := protodesc.NewFile(parsedDesc, nil)
			require.NoError(t, err)
			require.Equal(t, "monolith.internal.conf", string(fd.Package()))

			// Verify wire_gen.go import sorting matches wire's imports grouping.
			wireRaw, err := os.ReadFile(filepath.Join(target, "cmd", "server", "wire_gen.go"))
			require.NoError(t, err)
			require.Contains(t, string(wireRaw), tc.wantWireImport)

			// Verify proto go_package updated cleanly.
			protoRaw, err := os.ReadFile(filepath.Join(target, "internal", "conf", "conf.proto"))
			require.NoError(t, err)
			require.Contains(t, string(protoRaw), `option go_package = "`+tc.targetModule+`/internal/conf/gen;conf";`)

			// Verify generated TS and OpenAPI files are untouched byte-for-byte.
			gotTS, err := os.ReadFile(filepath.Join(target, "api", "gen", "ts", "todo", "v1", "index.ts"))
			require.NoError(t, err)
			require.Equal(t, origTS, string(gotTS))

			gotOpenAPI, err := os.ReadFile(filepath.Join(target, "internal", "assets", "openapi.yaml"))
			require.NoError(t, err)
			require.Equal(t, origOpenAPI, string(gotOpenAPI))

			// Verify frontend package scope and pnpm-lock updated.
			wantScope := "@" + tc.projectName
			webPkg, err := os.ReadFile(filepath.Join(target, "web", "package.json"))
			require.NoError(t, err)
			require.Contains(t, string(webPkg), `"`+wantScope+`/web"`)
			require.Contains(t, string(webPkg), `"`+wantScope+`/api": "workspace:*"`)

			lockRaw, err := os.ReadFile(filepath.Join(target, "pnpm-lock.yaml"))
			require.NoError(t, err)
			require.Contains(t, string(lockRaw), `'`+wantScope+`/api':`)

			apiTS, err := os.ReadFile(filepath.Join(target, "web", "src", "api.ts"))
			require.NoError(t, err)
			require.Contains(t, string(apiTS), `"`+wantScope+`/api/todo/v1"`)
		})
	}
}

func TestNewFromLocalTemplates_MonolithDefaultAndClean(t *testing.T) {
	tplDir := findSiblingTemplate(t, "sva-layout-monolith")

	for _, tc := range []struct {
		name        string
		projectName string
		modulePath  string
	}{
		{name: "short_module_runs_without_gen_and_zero_drift", projectName: "smoke-app", modulePath: "smoke-app"},
		{name: "domain_module_runs_without_gen_and_zero_drift", projectName: "acme-shop", modulePath: "github.com/acme/acme-shop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), tc.projectName)
			res, err := scaffold.BuildNewPlan(context.Background(), scaffold.NewOptions{
				Name:      tc.projectName,
				TargetDir: target,
				Layout:    project.LayoutMonolith,
				Repo:      tplDir,
				Module:    tc.modulePath,
			})
			require.NoError(t, err)
			require.Equal(t, "@"+tc.projectName+"/api", res.APIPackage)
			require.NoError(t, scaffold.ApplyNewPlan(res))
			assertNoGitkeep(t, target)

			goMod, err := os.ReadFile(filepath.Join(target, "go.mod"))
			require.NoError(t, err)
			require.Contains(t, string(goMod), "module "+tc.modulePath)
			require.NotContains(t, string(goMod), "sva-layout-monolith")

			apiPkg, err := os.ReadFile(filepath.Join(target, "api", "gen", "package.json"))
			require.NoError(t, err)
			require.Contains(t, string(apiPkg), `"name": "@`+tc.projectName+`/api"`)

			// 1. Before running sva gen: build, run tests, and boot HTTP server to verify zero init() panic.
			bins := buildAllServices(t, target, 1)
			runGoTestAll(t, target)
			smokeTestTodoServer(t, bins[0])
			require.NoError(t, os.RemoveAll(filepath.Join(target, "bin")))

			// 2. Verify sva gen --check reports zero drift immediately after sva new.
			assertGenCheckZeroDrift(t, target)
		})
	}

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

func TestNewFromLocalTemplates_MicroDefaultCleanAndAddService(t *testing.T) {
	tplDir := findSiblingTemplate(t, "sva-layout-micro")

	t.Run("default_short_module_runs_without_gen_and_zero_drift", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "micro-smoke")
		res, err := scaffold.BuildNewPlan(context.Background(), scaffold.NewOptions{
			Name:      "micro-smoke",
			TargetDir: target,
			Layout:    project.LayoutMicro,
			Repo:      tplDir,
			Module:    "micro-smoke",
		})
		require.NoError(t, err)
		require.Equal(t, "@micro-smoke/api", res.APIPackage)
		require.NoError(t, scaffold.ApplyNewPlan(res))
		assertNoGitkeep(t, target)

		bins := buildAllServices(t, target, 1)
		runGoTestAll(t, target)
		smokeTestTodoServer(t, bins[0])
		require.NoError(t, os.RemoveAll(filepath.Join(target, "app", "todo", "service", "bin")))

		assertGenCheckZeroDrift(t, target)
	})

	t.Run("clean_and_add_services", func(t *testing.T) {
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
	})
}

func buildAllServices(t *testing.T, root string, wantCount int) []string {
	t.Helper()
	services, _, err := project.DiscoverServices(root)
	require.NoError(t, err)
	require.Len(t, services, wantCount)
	binaries := make([]string, 0, len(services))
	for _, svc := range services {
		res, err := runner.CompileService(context.Background(), runner.BuildOptions{
			RootDir:    root,
			Service:    svc,
			CGOEnabled: "0",
			GOWORKOff:  true,
		})
		require.NoError(t, err)
		require.FileExists(t, res.Binary)
		binaries = append(binaries, res.Binary)
	}
	return binaries
}

func runGoTestAll(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("go", "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = project.SetEnv(os.Environ(), "GOWORK", "off")
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "go test failed: %s", string(out))
}

func assertGenCheckZeroDrift(t *testing.T, target string) {
	t.Helper()
	for _, args := range [][]string{{"init"}, {"add", "."}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = target
		out, err := cmd.CombinedOutput()
		require.NoErrorf(t, err, "git %v failed: %s", args, string(out))
	}
	rep, err := gen.Run(context.Background(), gen.Options{RootDir: target, Check: true})
	if err != nil {
		diffCmd := exec.Command("git", "diff")
		diffCmd.Dir = target
		diffOut, _ := diffCmd.CombinedOutput()
		t.Fatalf("sva gen --check reported drift: %v\ndrift=%v\ndiff:\n%s", err, rep.DriftFiles, string(diffOut))
	}
	require.Empty(t, rep.DriftFiles)
}

func smokeTestTodoServer(t *testing.T, binary string) {
	t.Helper()
	httpPort := reserveLoopbackPort(t)
	grpcPort := reserveLoopbackPort(t)

	confDir := t.TempDir()
	bootstrapYAML := fmt.Sprintf("server:\n  http:\n    listen:\n      addr: 127.0.0.1:%d\n  grpc:\n    listen:\n      addr: 127.0.0.1:%d\n", httpPort, grpcPort)
	require.NoError(t, os.WriteFile(filepath.Join(confDir, "bootstrap.yaml"), []byte(bootstrapYAML), 0o644))

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "-conf", confDir)
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	client := &http.Client{Timeout: 2 * time.Second}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", httpPort)

	deadline := time.Now().Add(10 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("server failed to become healthy; logs:\n%s", logs.String())
	}

	postResp, err := client.Post(baseURL+"/v1/todos", "application/json", strings.NewReader(`{"title":"smoke-item"}`))
	require.NoError(t, err)
	postBody, err := io.ReadAll(postResp.Body)
	_ = postResp.Body.Close()
	require.NoError(t, err)
	require.Equalf(t, http.StatusOK, postResp.StatusCode, "POST /v1/todos body: %s", string(postBody))

	getResp, err := client.Get(baseURL + "/v1/todos")
	require.NoError(t, err)
	getBody, err := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	require.NoError(t, err)
	require.Equalf(t, http.StatusOK, getResp.StatusCode, "GET /v1/todos body: %s", string(getBody))
	require.Contains(t, string(getBody), "smoke-item")
}

func reserveLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

func extractRawDescFromPB(t *testing.T, src []byte, constName string) []byte {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.pb.go", src, 0)
	require.NoError(t, err)

	var eval func(ast.Expr) []byte
	eval = func(expr ast.Expr) []byte {
		switch e := expr.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(e.Value)
			require.NoError(t, err)
			return []byte(s)
		case *ast.BinaryExpr:
			return append(eval(e.X), eval(e.Y)...)
		default:
			t.Fatalf("unexpected rawDesc expr type %T", expr)
			return nil
		}
	}

	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.CONST {
			continue
		}
		for _, spec := range genDecl.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if ok && len(vs.Names) == 1 && vs.Names[0].Name == constName {
				return eval(vs.Values[0])
			}
		}
	}
	t.Fatalf("const %s not found", constName)
	return nil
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
