package cli

import (
	"fmt"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/runner"
	"github.com/spf13/cobra"
)

func newBuildCommand(rt *Runtime) *cobra.Command {
	var (
		all    bool
		outDir string
		cgo    bool
	)

	cmd := &cobra.Command{
		Use:   "build [service/path...]",
		Short: "Build Servora service binaries with CGO_ENABLED=0 and GOWORK=off",
		RunE: func(cmd *cobra.Command, args []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}

			// Default to building all discovered services when no explicit service filter is passed.
			buildAll := all || len(args) == 0
			services, layout, err := project.ResolveServices(rootDir, args, buildAll)
			if err != nil {
				return err
			}

			cgoVal := "0"
			if cgo {
				cgoVal = "1"
			}

			results := make([]runner.BuildResult, 0, len(services))
			multi := len(services) > 1
			for _, svc := range services {
				outPath := runner.DefaultBinaryPath(svc, outDir, multi)
				res, bErr := runner.CompileService(cmd.Context(), runner.BuildOptions{
					RootDir:    rootDir,
					Service:    svc,
					OutputPath: outPath,
					CGOEnabled: cgoVal,
					GOWORKOff:  true,
					Stderr:     rt.Streams.Err,
				})
				if bErr != nil {
					return bErr
				}
				results = append(results, res)
			}

			payload := struct {
				Layout   project.LayoutKind   `json:"layout" yaml:"layout"`
				Services []runner.BuildResult `json:"services" yaml:"services"`
			}{
				Layout:   layout,
				Services: results,
			}

			rows := make([][]string, 0, len(results))
			for _, r := range results {
				rows = append(rows, []string{r.Service, r.Version, fmt.Sprintf("%dms", r.DurationMs), r.Binary})
			}
			notes := []string{}
			if len(results) == 0 {
				notes = append(notes, "No runnable services found yet (use `sva add service <name>` in micro projects).")
			}

			return rt.Printer.Result(payload, output.Card{
				Title:   "Build succeeded",
				Fields:  []output.Field{{Key: "Layout", Value: string(layout)}, {Key: "Built", Value: fmt.Sprintf("%d service(s)", len(results))}},
				Headers: []string{"SERVICE", "VERSION", "TIME", "BINARY"},
				Rows:    rows,
				Notes:   notes,
			})
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "Build all services in micro layout")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Output directory for built binaries")
	cmd.Flags().BoolVar(&cgo, "cgo", false, "Enable CGO (default false)")

	return cmd
}
