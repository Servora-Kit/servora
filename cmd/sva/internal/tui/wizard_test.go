package tui

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFormatAndEchoCommand(t *testing.T) {
	t.Parallel()

	line := FormatEquivalentCommand("add", "service", "order", "--http-port", "8010", "--grpc-port", "9010")
	require.Equal(t, "sva add service order --http-port 8010 --grpc-port 9010", line)

	var stderr bytes.Buffer
	EchoCommand(&stderr, "new", "acme-shop", "--layout", "micro", "--clean")
	require.Contains(t, stderr.String(), "sva new acme-shop --layout micro --clean")
}
