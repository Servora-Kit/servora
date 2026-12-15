package cli

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"charm.land/huh/v2"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/runner"
	"github.com/Servora-Kit/servora/cmd/sva/internal/tui"
	"github.com/spf13/cobra"
)

func newRunCommand(rt *Runtime) *cobra.Command {
	var (
		all   bool
		watch bool
	)

	cmd := &cobra.Command{
		Use:   "run [service/path...]",
		Short: "Compile and run one or more Servora services with process-group cleanup and optional --watch hot reload",
		RunE: func(cmd *cobra.Command, args []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}

			allServices, layout, err := project.DiscoverServices(rootDir)
			if err != nil {
				return err
			}
			if len(allServices) == 0 {
				return output.PreconditionError("no runnable services found in workspace (run `sva add service <name>` first)")
			}

			var selected []project.ServiceInfo
			usedWizard := false
			if len(args) > 0 || all || layout == project.LayoutMonolith || len(allServices) == 1 {
				selected, _, err = project.ResolveServices(rootDir, args, all)
				if err != nil {
					return err
				}
			} else {
				if rt.Env.NonInteractive {
					return output.UsageMissingFlags(
						[]string{"<service...>", "--all"},
						"sva run --all --watch",
						"multiple services detected in non-interactive mode; specify service name(s) or --all",
					)
				}

				options := make([]huh.Option[string], 0, len(allServices))
				for _, svc := range allServices {
					options = append(options, huh.NewOption(formatServiceOptionLabel(svc), svc.Name))
				}
				var chosenNames []string
				fields := []huh.Field{
					huh.NewMultiSelect[string]().
						Title("Select service(s) to run").
						Options(options...).
						Validate(func(v []string) error {
							if len(v) == 0 {
								return fmt.Errorf("select at least one service")
							}
							return nil
						}).
						Value(&chosenNames),
				}
				if !cmd.Flags().Changed("watch") {
					fields = append(fields, huh.NewConfirm().
						Title("Enable hot reload (--watch)?").
						Value(&watch))
				}
				if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(fields...)); err != nil {
					return err
				}
				usedWizard = true
				selected, _, err = project.ResolveServices(rootDir, chosenNames, false)
				if err != nil {
					return err
				}
			}

			if usedWizard {
				echoArgs := []string{"run"}
				if len(selected) == len(allServices) {
					echoArgs = append(echoArgs, "--all")
				} else {
					for _, svc := range selected {
						echoArgs = append(echoArgs, svc.Name)
					}
				}
				if watch {
					echoArgs = append(echoArgs, "--watch")
				}
				tui.EchoCommand(rt.Streams.Err, echoArgs...)
			}

			names := make([]string, 0, len(selected))
			for _, svc := range selected {
				names = append(names, svc.Name)
			}

			sigCtx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			sink := tui.NewInlineLogSink(rt.Streams.Err, names, rt.Env.NonInteractive)
			return runner.Run(sigCtx, runner.RunOptions{
				RootDir:   rootDir,
				Services:  selected,
				Watch:     watch,
				GOWORKOff: true,
				Sink:      sink,
			})
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "Run all services in micro layout concurrently")
	cmd.Flags().BoolVar(&watch, "watch", false, "Watch source files and hot-reload affected services")

	return cmd
}

func formatServiceOptionLabel(svc project.ServiceInfo) string {
	if svc.HTTPPort > 0 && svc.GRPCPort > 0 {
		return fmt.Sprintf("%s (HTTP :%d, gRPC :%d)", svc.Name, svc.HTTPPort, svc.GRPCPort)
	}
	if svc.HTTPPort > 0 {
		return fmt.Sprintf("%s (HTTP :%d)", svc.Name, svc.HTTPPort)
	}
	return fmt.Sprintf("%s (%s)", svc.Name, svc.RelDir)
}
