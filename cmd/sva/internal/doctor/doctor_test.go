package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDoctorMissingOptionalJustStaysHealthyAndNeverExecsProtocPlugin(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte(`module example.com/demo

go 1.27.3

tool (
	google.golang.org/protobuf/cmd/protoc-gen-go
	github.com/google/wire/cmd/wire
)
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "justfile"), []byte("default:\n\t@echo hi\n"), 0o644))

	probe := Probe{
		LookPath: func(file string) (string, error) {
			if file == "just" {
				return "", errors.New("not found")
			}
			return "/usr/local/bin/" + file, nil
		},
		Run: func(_ context.Context, _ string, _ []string, name string, args ...string) (string, error) {
			require.NotContains(t, name, "protoc-gen-", "must never invoke protoc-gen-* directly")
			if name == "go" && len(args) >= 4 && args[0] == "list" {
				return "main " + args[3], nil
			}
			return name + " 1.0.0", nil
		},
	}

	report := RunWithProbe(context.Background(), root, probe)
	require.True(t, report.Healthy, "missing optional just must not fail doctor")

	byName := make(map[string]Item, len(report.Items))
	for _, it := range report.Items {
		byName[it.Name] = it
	}
	require.Equal(t, StatusOK, byName["go"].Status)
	require.Equal(t, StatusOK, byName["git"].Status)
	require.Equal(t, StatusOK, byName["buf"].Status)
	require.Equal(t, StatusOK, byName["protoc-gen-go"].Status)
	require.Equal(t, StatusOK, byName["wire"].Status)
	require.Equal(t, TierOptional, byName["just"].Tier)
	require.Equal(t, StatusOptionalMissing, byName["just"].Status)
}

func TestDoctorMissingRequiredToolMarksUnhealthy(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	probe := Probe{
		LookPath: func(file string) (string, error) {
			if file == "buf" {
				return "", errors.New("not found")
			}
			return "/usr/bin/" + file, nil
		},
		Run: func(_ context.Context, _ string, _ []string, name string, _ ...string) (string, error) {
			return name + " ok", nil
		},
	}

	report := RunWithProbe(context.Background(), root, probe)
	require.False(t, report.Healthy)
}
