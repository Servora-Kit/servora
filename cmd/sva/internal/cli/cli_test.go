package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Servora-Kit/servora/cmd/sva/internal/cli"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/stretchr/testify/require"
)

func TestExecute_NonInteractiveMissingFlagsJSON(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	code := cli.Execute(
		context.Background(),
		cli.Streams{
			In:          strings.NewReader(""),
			Out:         &stdout,
			Err:         &stderr,
			IsStdinTTY:  true,
			IsStdoutTTY: true,
			WorkDir:     t.TempDir(),
			Getenv: func(k string) string {
				if k == "ANTIGRAVITY_AGENT" {
					return "1"
				}
				return ""
			},
		},
		[]string{"new"},
		"v0.1.0",
		"abc1234",
	)

	require.Equal(t, output.ExitUsage, code)
	require.Empty(t, stdout.String(), "non-interactive error must not pollute stdout")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(stderr.Bytes(), &payload))
	require.Equal(t, float64(output.ExitUsage), payload["exit_code"])
	require.Contains(t, payload["missing_flags"], "<name>")
	require.Contains(t, payload["missing_flags"], "--layout")
	require.NotEmpty(t, payload["example"])
}

func TestExecute_JSONOutputCleanStdout(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/shop\n\ngo 1.27.3\n"), 0o644))

	var stdout, stderr bytes.Buffer
	code := cli.Execute(
		context.Background(),
		cli.Streams{
			In:      strings.NewReader(""),
			Out:     &stdout,
			Err:     &stderr,
			WorkDir: root,
			Getenv:  func(string) string { return "" },
		},
		[]string{"-o", "json", "--non-interactive", "add", "proto", "order/v1/order.proto", "--dry-run"},
		"v0.1.0",
		"abc1234",
	)

	require.Equal(t, output.ExitOK, code, "stderr: %s", stderr.String())
	var payload map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &payload))
	require.Equal(t, "proto/order/v1/order.proto", payload["path"])
	require.Equal(t, true, payload["dry_run"])
}

func TestExecute_ProgressiveWizardSkipsProvidedFlagsAndEchoesCommand(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/cloud\n\ngo 1.27.3\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "buf.yaml"), []byte("version: v2\nmodules:\n  - path: proto\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "app"), 0o755))

	// --http-port is already supplied, so accessible huh form should only prompt for service name and gRPC port.
	var stdout, stderr bytes.Buffer
	code := cli.Execute(
		context.Background(),
		cli.Streams{
			In:          &lineReader{lines: []string{"billing\n", "9050\n"}},
			Out:         &stdout,
			Err:         &stderr,
			IsStdinTTY:  true,
			IsStdoutTTY: true,
			Accessible:  true,
			WorkDir:     root,
			Getenv:      func(string) string { return "" },
		},
		[]string{"-o", "json", "add", "service", "--http-port", "8050"},
		"v0.1.0",
		"abc1234",
	)

	require.Equal(t, output.ExitOK, code, "stderr: %s", stderr.String())
	require.Contains(t, stderr.String(), "sva add service billing --http-port 8050 --grpc-port 9050")
	require.FileExists(t, filepath.Join(root, "app", "billing", "service", "cmd", "server", "main.go"))

	// Even when TUI ran on stderr, stdout remains a clean single JSON object!
	var payload map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &payload))
	require.Equal(t, "billing", payload["service"])
	require.Equal(t, float64(8050), payload["http_port"])
	require.Equal(t, float64(9050), payload["grpc_port"])
}

func TestExecute_RunMultiServiceNonInteractiveRequiresTargets(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/acme/cloud\n\ngo 1.27.3\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "app", "alpha", "service", "cmd", "server"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "app", "beta", "service", "cmd", "server"), 0o755))

	var stdout, stderr bytes.Buffer
	code := cli.Execute(
		context.Background(),
		cli.Streams{
			In:      strings.NewReader(""),
			Out:     &stdout,
			Err:     &stderr,
			WorkDir: root,
			Getenv:  func(string) string { return "" },
		},
		[]string{"--non-interactive", "run"},
		"v0.1.0",
		"abc1234",
	)

	require.Equal(t, output.ExitUsage, code)
	require.Empty(t, stdout.String())

	var payload map[string]any
	require.NoError(t, json.Unmarshal(stderr.Bytes(), &payload))
	require.Contains(t, payload["missing_flags"], "<service...>")
	require.Contains(t, payload["missing_flags"], "--all")
}

type lineReader struct {
	lines []string
	idx   int
}

func (r *lineReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.lines) {
		return 0, io.EOF
	}
	n := copy(p, r.lines[r.idx])
	r.idx++
	return n, nil
}
