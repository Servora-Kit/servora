package cli

import (
	"github.com/Servora-Kit/servora/cmd/sva/internal/gen"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/spf13/cobra"
)

func newGenCommand(rt *Runtime) *cobra.Command {
	var opts gen.Options

	cmd := &cobra.Command{
		Use:   "gen",
		Short: "Generate Protobuf (Go/TS), private config, OpenAPI, //go:generate, and Wire artifacts",
		RunE: func(cmd *cobra.Command, _ []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}
			opts.RootDir = rootDir
			opts.LogWriter = rt.Streams.Err

			report, runErr := gen.Run(cmd.Context(), opts)
			if runErr != nil {
				return runErr
			}

			rows := make([][]string, 0, len(report.Steps))
			for _, step := range report.Steps {
				rows = append(rows, []string{step.Step, step.Target, step.Status, step.Detail})
			}

			title := "Code generation succeeded"
			if opts.Check {
				title = "Generated files verified clean"
			}
			return rt.Printer.Result(report, output.Card{
				Title:   title,
				Fields:  []output.Field{{Key: "Layout", Value: string(report.Layout)}},
				Headers: []string{"STEP", "TARGET", "STATUS", "DETAIL"},
				Rows:    rows,
			})
		},
	}

	cmd.Flags().BoolVar(&opts.Proto, "proto", false, "Generate public Protobuf Go and TypeScript code")
	cmd.Flags().BoolVar(&opts.Conf, "conf", false, "Generate private service internal/conf Protobuf code")
	cmd.Flags().BoolVar(&opts.OpenAPI, "openapi", false, "Generate merged OpenAPI specs")
	cmd.Flags().BoolVar(&opts.GoGenerate, "generate", false, "Run go generate on packages containing //go:generate directives")
	cmd.Flags().BoolVar(&opts.Wire, "wire", false, "Run go tool wire on services")
	cmd.Flags().BoolVar(&opts.Fresh, "fresh", false, "Clean generated outputs and bootstrap base *.pb.go before regenerating")
	cmd.Flags().BoolVar(&opts.Check, "check", false, "Run under GOWORK=off and verify zero tracked or untracked generated drift")

	return cmd
}
