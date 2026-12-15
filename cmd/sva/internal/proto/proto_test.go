package proto_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/proto"
	"github.com/stretchr/testify/require"
)

func TestBuildAddProtoAndScan(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/shop\n\ngo 1.27.3\n"), 0o644))

	res, err := proto.BuildAddProtoPlan(proto.AddProtoOptions{
		RootDir: root,
		Path:    "order/v1/order.proto",
	})
	require.NoError(t, err)
	require.Equal(t, "proto/order/v1/order.proto", res.Path)
	require.Equal(t, "order.v1", res.Package)
	require.Equal(t, "github.com/acme/shop/api/gen/go/order/v1;orderv1", res.GoPackage)
	require.NoError(t, proto.ApplyAddProtoPlan(res))

	// Add a non-service errors.proto to ensure ScanServiceProtos filters properly.
	errProto := `syntax = "proto3";
package order.v1;
enum ErrorReason { ERROR_REASON_UNSPECIFIED = 0; }
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "proto", "order", "v1", "errors.proto"), []byte(errProto), 0o644))

	parsed, err := proto.ParseProtoFile(root, res.Path)
	require.NoError(t, err)
	require.Equal(t, "order.v1", parsed.Package)
	require.Equal(t, "github.com/acme/shop/api/gen/go/order/v1", parsed.GoPackagePath)
	require.Equal(t, "orderv1", parsed.GoPackageName)
	require.Len(t, parsed.Services, 1)
	require.Equal(t, "OrderService", parsed.Services[0].Name)
	require.Len(t, parsed.Services[0].Methods, 5)

	scanned, err := proto.ScanServiceProtos(root)
	require.NoError(t, err)
	require.Len(t, scanned, 1)
	require.Equal(t, "proto/order/v1/order.proto", scanned[0].RelPath)
}

func TestBuildAddServer_CreateAndIncrementalASTAppend(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/shop\n\ngo 1.27.3\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cmd", "server"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal", "service"), 0o755))

	protoRes, err := proto.BuildAddProtoPlan(proto.AddProtoOptions{
		RootDir: root,
		Path:    "order/v1/order.proto",
	})
	require.NoError(t, err)
	require.NoError(t, proto.ApplyAddProtoPlan(protoRes))

	// 1. Initial creation writes all 5 RPC stubs.
	srvRes, err := proto.BuildAddServerPlan(proto.AddServerOptions{
		RootDir:   root,
		ProtoPath: protoRes.Path,
	})
	require.NoError(t, err)
	require.Equal(t, "internal/service", srvRes.TargetDir)
	require.Len(t, srvRes.AddedMethods, 5)
	require.NoError(t, proto.ApplyAddServerPlan(srvRes))

	goFile := filepath.Join(root, "internal", "service", "order.go")
	rawGo, err := os.ReadFile(goFile)
	require.NoError(t, err)

	// Simulate user editing GetOrder body and adding a custom import.
	customGo := strings.Replace(
		string(rawGo),
		`import (`,
		"import (\n\t\"log/slog\"",
		1,
	)
	customGo = strings.Replace(
		customGo,
		`return nil, status.Errorf(codes.Unimplemented, "method GetOrder not implemented")`,
		`slog.InfoContext(ctx, "custom-handwritten-body"); return &orderv1.Order{Name: req.GetName()}, nil`,
		1,
	)
	require.NoError(t, os.WriteFile(goFile, []byte(customGo), 0o644))

	// Add one new RPC to order.proto.
	absProto := filepath.Join(root, filepath.FromSlash(protoRes.Path))
	rawProto, err := os.ReadFile(absProto)
	require.NoError(t, err)
	updatedProto := strings.Replace(
		string(rawProto),
		"  // DeleteOrder removes a order resource.",
		"  // ArchiveOrder archives an order.\n  rpc ArchiveOrder(GetOrderRequest) returns (Order);\n\n  // DeleteOrder removes a order resource.",
		1,
	)
	require.NoError(t, os.WriteFile(absProto, []byte(updatedProto), 0o644))

	// 2. Incremental AST append adds ONLY ArchiveOrder and preserves handwritten code + imports.
	appendRes, err := proto.BuildAddServerPlan(proto.AddServerOptions{
		RootDir:   root,
		ProtoPath: protoRes.Path,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"OrderService.ArchiveOrder"}, appendRes.AddedMethods)
	require.NoError(t, proto.ApplyAddServerPlan(appendRes))

	finalGo, err := os.ReadFile(goFile)
	require.NoError(t, err)
	require.Contains(t, string(finalGo), `"log/slog"`)
	require.Contains(t, string(finalGo), `custom-handwritten-body`)
	require.Contains(t, string(finalGo), `func (s *OrderService) ArchiveOrder(`)

	// 3. Running again is a no-op.
	noopRes, err := proto.BuildAddServerPlan(proto.AddServerOptions{
		RootDir:   root,
		ProtoPath: protoRes.Path,
	})
	require.NoError(t, err)
	require.Empty(t, noopRes.AddedMethods)
	require.Empty(t, noopRes.Plan.Ops)
}

func TestBuildAddServer_AmbiguousMicroReturnsExitUsage(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/cloud\n\ngo 1.27.3\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "app", "alpha", "service"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "app", "beta", "service"), 0o755))

	protoRes, err := proto.BuildAddProtoPlan(proto.AddProtoOptions{
		RootDir: root,
		Path:    "common/v1/common.proto",
	})
	require.NoError(t, err)
	require.NoError(t, proto.ApplyAddProtoPlan(protoRes))

	_, err = proto.BuildAddServerPlan(proto.AddServerOptions{
		RootDir:   root,
		ProtoPath: protoRes.Path,
	})
	require.Error(t, err)
	require.Equal(t, output.ExitUsage, output.ExitCodeOf(err))

	var ce *output.Error
	require.ErrorAs(t, err, &ce)
	require.Equal(t, []string{"--service"}, ce.MissingFlags)
	require.NotEmpty(t, ce.Example)
}
