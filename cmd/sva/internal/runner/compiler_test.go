package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/stretchr/testify/require"
)

func TestCompileServiceInjectsVersionFallbackAndName(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cmdDir := filepath.Join(root, "cmd", "server")
	require.NoError(t, os.MkdirAll(cmdDir, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n\ngo 1.27.3\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(`package main

import "fmt"

var (
	Name    = "unset"
	Version = "unset"
)

func main() {
	fmt.Printf("%s@%s", Name, Version)
}
`), 0o644))

	services, layout, err := project.DiscoverServices(root)
	require.NoError(t, err)
	require.Equal(t, project.LayoutMonolith, layout)
	require.Len(t, services, 1)

	res, err := CompileService(context.Background(), BuildOptions{
		RootDir:    root,
		Service:    services[0],
		CGOEnabled: "0",
		GOWORKOff:  true,
	})
	require.NoError(t, err)
	require.Equal(t, "dev", res.Version)

	out, err := exec.Command(res.Binary).CombinedOutput()
	require.NoError(t, err)
	require.Equal(t, "sample.service@dev", string(out))
}
