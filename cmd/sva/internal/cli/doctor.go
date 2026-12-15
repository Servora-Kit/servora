package cli

import (
	"github.com/Servora-Kit/servora/cmd/sva/internal/doctor"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/spf13/cobra"
)

func newDoctorCommand(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose required system tools, go.mod codegen plugins, and optional helpers",
		RunE: func(cmd *cobra.Command, _ []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}

			report := doctor.Run(cmd.Context(), rootDir)
			rows := make([][]string, 0, len(report.Items))
			for _, item := range report.Items {
				info := item.Version
				if info == "" {
					info = item.Detail
				}
				rows = append(rows, []string{item.Name, string(item.Tier), string(item.Status), info})
			}

			title := "Toolchain check passed"
			if !report.Healthy {
				title = "Toolchain check found missing or broken required tools"
			}
			if err := rt.Printer.Result(report, output.Card{
				Title:   title,
				Headers: []string{"TOOL", "TIER", "STATUS", "VERSION / DETAIL"},
				Rows:    rows,
			}); err != nil {
				return err
			}
			if !report.Healthy {
				return output.UnavailableError("one or more required tools or go.mod plugins failed doctor check", nil)
			}
			return nil
		},
	}
}
