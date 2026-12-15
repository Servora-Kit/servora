package workspacewrite

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/stretchr/testify/require"
)

func TestApplyAtomicCreateAndConflictLeavesNoResidue(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	existing := filepath.Join(root, "existing.txt")
	require.NoError(t, os.WriteFile(existing, []byte("original"), 0o644))

	plan := Plan{
		RootDir: root,
		Ops: []Op{
			{Path: "sub/new.txt", Kind: OpCreate, Content: []byte("should-not-exist")},
			{Path: "existing.txt", Kind: OpCreate, Content: []byte("conflict")},
		},
	}
	err := Apply(plan)
	require.Error(t, err)
	require.Equal(t, output.ExitConflict, output.ExitCodeOf(err))

	_, statErr := os.Stat(filepath.Join(root, "sub/new.txt"))
	require.True(t, os.IsNotExist(statErr), "conflict must leave target dir clean without partial files")

	raw, readErr := os.ReadFile(existing)
	require.NoError(t, readErr)
	require.Equal(t, "original", string(raw))
}

func TestApplyUpdateHashGuardAndSuccess(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	target := filepath.Join(root, "a.txt")
	require.NoError(t, os.WriteFile(target, []byte("v1"), 0o644))

	err := Apply(Plan{
		RootDir: root,
		Ops: []Op{
			{Path: "a.txt", Kind: OpUpdate, Content: []byte("v2"), ExpectedSHA256: SHA256Hex([]byte("stale"))},
		},
	})
	require.Equal(t, output.ExitConflict, output.ExitCodeOf(err))

	require.NoError(t, Apply(Plan{
		RootDir: root,
		Ops: []Op{
			{Path: "a.txt", Kind: OpUpdate, Content: []byte("v2"), ExpectedSHA256: SHA256Hex([]byte("v1"))},
			{Path: "b/c.txt", Kind: OpCreate, Content: []byte("hello"), Mode: 0o644},
		},
	}))

	gotA, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "v2", string(gotA))

	gotC, err := os.ReadFile(filepath.Join(root, "b/c.txt"))
	require.NoError(t, err)
	require.Equal(t, "hello", string(gotC))
}
