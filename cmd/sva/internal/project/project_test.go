package project

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDetectLayoutWithoutJustfile(t *testing.T) {
	t.Parallel()

	mono := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(mono, "cmd", "server"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(mono, "internal"), 0o755))
	layout, err := DetectLayout(mono)
	require.NoError(t, err)
	require.Equal(t, LayoutMonolith, layout)

	micro := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(micro, "app", "todo", "service", "configs"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(micro, "app", "todo", "service", "configs", "bootstrap.yaml"),
		[]byte("server:\n  http:\n    listen:\n      addr: \"0.0.0.0:8000\"\n  grpc:\n    listen:\n      addr: \"0.0.0.0:9000\"\n"),
		0o644,
	))

	layout, err = DetectLayout(micro)
	require.NoError(t, err)
	require.Equal(t, LayoutMicro, layout)

	services, gotLayout, err := DiscoverServices(micro)
	require.NoError(t, err)
	require.Equal(t, LayoutMicro, gotLayout)
	require.Len(t, services, 1)
	require.Equal(t, "todo", services[0].Name)
	require.Equal(t, 8000, services[0].HTTPPort)
	require.Equal(t, 9000, services[0].GRPCPort)

	h, g := SuggestNextPorts(services)
	require.Equal(t, 8010, h)
	require.Equal(t, 9010, g)

	// Empty micro workspace (e.g. after --clean) still detects micro layout.
	emptyMicro := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(emptyMicro, "app"), 0o755))
	layout, err = DetectLayout(emptyMicro)
	require.NoError(t, err)
	require.Equal(t, LayoutMicro, layout)
}
