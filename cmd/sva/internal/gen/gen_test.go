package gen

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGenEmptyProtoSkipsCleanlyAndScansGoGenerate(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cmd", "server"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal", "data"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "api", "gen", "go"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/clean\n\ngo 1.27.3\n"), 0o644))
	// Generated dir //go:generate must be ignored.
	require.NoError(t, os.WriteFile(filepath.Join(root, "api", "gen", "go", "ignored.go"), []byte("package gen\n//go:generate echo nope\n"), 0o644))

	report, err := Run(context.Background(), Options{RootDir: root})
	require.NoError(t, err)
	require.NotEmpty(t, report.Steps)

	statusByStep := make(map[string]string, len(report.Steps))
	for _, s := range report.Steps {
		statusByStep[s.Step] = s.Status
	}
	require.Equal(t, "skipped", statusByStep["proto"])
	require.Equal(t, "skipped", statusByStep["go-generate"])

	// Now add a real //go:generate directive in internal/data.
	require.NoError(t, os.WriteFile(filepath.Join(root, "internal", "data", "gen.go"), []byte("package data\n//go:generate echo hello\n"), 0o644))
	dirs, err := scanGoGenerateDirs(root)
	require.NoError(t, err)
	require.Equal(t, []string{"internal/data"}, dirs)
}

func TestMatchMicroServiceProtoDir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "proto", "app", "todo", "v1"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, "proto", "app", "todo", "v1", "todo.proto"),
		[]byte("syntax = \"proto3\";\npackage app.todo.v1;\nservice TodoService {}\n"),
		0o644,
	))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "proto", "app", "types", "v1"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, "proto", "app", "types", "v1", "types.proto"),
		[]byte("syntax = \"proto3\";\npackage app.types.v1;\nmessage Foo {}\n"),
		0o644,
	))

	require.Equal(t, "proto/app/todo", matchMicroServiceProtoDir(root, "todo"))
	require.Equal(t, "", matchMicroServiceProtoDir(root, "types"))
	require.Equal(t, "", matchMicroServiceProtoDir(root, "order"))
}
