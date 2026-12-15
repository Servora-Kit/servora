package output

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrinterJSONResultAndErrorSeparation(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	p := &Printer{
		Stdout:         &stdout,
		Stderr:         &stderr,
		Format:         FormatJSON,
		NonInteractive: true,
	}

	p.Logf("diagnostic step")
	require.NoError(t, p.Result(map[string]string{"project": "demo"}, Card{Title: "ignored"}))

	var decoded map[string]string
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &decoded))
	require.Equal(t, "demo", decoded["project"])
	require.Contains(t, stderr.String(), "diagnostic step")
}

func TestPrinterNonInteractiveMissingFlagsEnvelope(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	p := &Printer{
		Stdout:         &stdout,
		Stderr:         &stderr,
		Format:         FormatHuman,
		NonInteractive: true,
	}

	err := UsageMissingFlags(
		[]string{"--layout"},
		"sva new demo --layout monolith",
		"missing required flags in non-interactive mode",
	)
	require.Equal(t, ExitUsage, ExitCodeOf(err))

	p.RenderError(err)
	require.Empty(t, stdout.String())

	var envelope Error
	require.NoError(t, json.Unmarshal(stderr.Bytes(), &envelope))
	require.Equal(t, ExitUsage, envelope.ExitCode)
	require.Equal(t, []string{"--layout"}, envelope.MissingFlags)
	require.Equal(t, "sva new demo --layout monolith", envelope.Example)
}
