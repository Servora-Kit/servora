package cli

import (
	"fmt"

	"charm.land/huh/v2"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/tui"
	"github.com/Servora-Kit/servora/cmd/sva/internal/upgrade"
	"github.com/spf13/cobra"
)

func newUpgradeCommand(rt *Runtime) *cobra.Command {
	var (
		target     string
		web        bool
		webVersion string
		dryRun     bool
		skipTidy   bool
	)

	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Align servora root, submodules, tool plugins, and optional @servora/proto-utils versions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}

			usedWizard := false
			if !rt.Env.NonInteractive && !cmd.Flags().Changed("target") {
				versions, vErr := upgrade.ListAvailableVersions(cmd.Context(), rootDir)
				if vErr == nil && len(versions) > 0 {
					limit := min(len(versions), 10)
					options := make([]huh.Option[string], 0, limit)
					for i, v := range versions[:limit] {
						label := v
						if i == 0 {
							label = v + " (latest)"
						}
						options = append(options, huh.NewOption(label, v))
					}
					target = versions[0]
					fields := []huh.Field{
						huh.NewSelect[string]().
							Title("Target Servora version").
							Options(options...).
							Value(&target),
					}
					if !cmd.Flags().Changed("web") && upgrade.HasWebProtoUtils(rootDir) {
						fields = append(fields, huh.NewConfirm().
							Title("Also sync frontend @servora/proto-utils?").
							Value(&web))
					}
					if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(fields...)); err != nil {
						return err
					}
					usedWizard = true
				}
			}

			res, err := upgrade.BuildPlan(cmd.Context(), upgrade.Options{
				RootDir:    rootDir,
				Target:     target,
				Web:        web,
				WebVersion: webVersion,
				DryRun:     dryRun,
				SkipTidy:   skipTidy,
			})
			if err != nil {
				return err
			}

			if usedWizard && !dryRun && len(res.Plan.Ops) > 0 {
				confirm := true
				title := fmt.Sprintf("Apply upgrade to %s (%d Go module(s), %d web file(s))?", res.TargetVersion, len(res.GoChanges), len(res.WebChanges))
				if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(
					huh.NewConfirm().Title(title).Value(&confirm),
				)); err != nil {
					return err
				}
				if !confirm {
					return output.PreconditionError("upgrade cancelled by user")
				}
			}

			if usedWizard {
				echoArgs := []string{"upgrade", "--target", res.TargetVersion}
				if web {
					echoArgs = append(echoArgs, "--web")
				}
				if dryRun {
					echoArgs = append(echoArgs, "--dry-run")
				}
				tui.EchoCommand(rt.Streams.Err, echoArgs...)
			}

			if err := upgrade.Apply(cmd.Context(), res, skipTidy); err != nil {
				return err
			}

			rows := make([][]string, 0, len(res.GoChanges)+len(res.WebChanges))
			for _, ch := range res.GoChanges {
				rows = append(rows, []string{"go", ch.Module, ch.OldVersion, ch.NewVersion})
			}
			for _, ch := range res.WebChanges {
				rows = append(rows, []string{"web", ch.File, ch.OldVersion, ch.NewVersion})
			}

			title := fmt.Sprintf("Upgraded Servora dependencies to %s", res.TargetVersion)
			if dryRun {
				title = fmt.Sprintf("Upgrade preview (%s)", res.TargetVersion)
			} else if len(rows) == 0 {
				title = fmt.Sprintf("Already up to date (%s)", res.TargetVersion)
			}

			return rt.Printer.Result(res, output.Card{
				Title:   title,
				Headers: []string{"TYPE", "TARGET", "FROM", "TO"},
				Rows:    rows,
			})
		},
	}

	cmd.Flags().StringVar(&target, "target", "latest", "Target Servora version (vX.Y.Z or latest)")
	cmd.Flags().BoolVar(&web, "web", false, "Also upgrade frontend @servora/proto-utils package")
	cmd.Flags().StringVar(&webVersion, "web-version", "", "Explicit npm range for @servora/proto-utils (e.g. ^0.3.0)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview planned version changes without writing files")
	cmd.Flags().BoolVar(&skipTidy, "skip-tidy", false, "Skip running go mod tidy after updating go.mod")

	return cmd
}
