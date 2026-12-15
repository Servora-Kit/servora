package upgrade

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildPlanAndApplyAlignsAllServoraModulesAndWeb(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	goMod := `module example.com/shop

go 1.27.3

require (
	github.com/Servora-Kit/servora v0.16.0
	github.com/Servora-Kit/servora/infra/redis v0.16.0
	github.com/Servora-Kit/servora/wire v0.16.0
)
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte(goMod), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "api", "gen"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, "api", "gen", "package.json"),
		[]byte("{\n  \"name\": \"@shop/api\",\n  \"dependencies\": {\n    \"@servora/proto-utils\": \"^0.2.0\"\n  }\n}\n"),
		0o644,
	))

	// Dry-run does not modify files.
	dryRes, err := BuildPlan(context.Background(), Options{
		RootDir:    root,
		Target:     "v0.17.0",
		Web:        true,
		WebVersion: "^0.3.0",
		DryRun:     true,
		SkipTidy:   true,
	})
	require.NoError(t, err)
	require.Len(t, dryRes.GoChanges, 3)
	require.Len(t, dryRes.WebChanges, 1)
	require.NoError(t, Apply(context.Background(), dryRes, true))

	stillOld, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)
	require.Contains(t, string(stillOld), "v0.16.0")

	// Real apply updates go.mod and package.json atomically.
	res, err := BuildPlan(context.Background(), Options{
		RootDir:    root,
		Target:     "v0.17.0",
		Web:        true,
		WebVersion: "^0.3.0",
		SkipTidy:   true,
	})
	require.NoError(t, err)
	require.NoError(t, Apply(context.Background(), res, true))

	updatedMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)
	require.NotContains(t, string(updatedMod), "v0.16.0")
	require.Contains(t, string(updatedMod), "github.com/Servora-Kit/servora v0.17.0")
	require.Contains(t, string(updatedMod), "github.com/Servora-Kit/servora/infra/redis v0.17.0")
	require.Contains(t, string(updatedMod), "github.com/Servora-Kit/servora/wire v0.17.0")

	updatedPkg, err := os.ReadFile(filepath.Join(root, "api", "gen", "package.json"))
	require.NoError(t, err)
	require.Contains(t, string(updatedPkg), `"@servora/proto-utils": "^0.3.0"`)
}
