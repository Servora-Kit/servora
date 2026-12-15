package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/huh/v2"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/scaffold"
	"github.com/Servora-Kit/servora/cmd/sva/internal/tui"
	"github.com/spf13/cobra"
)

func newNewCommand(rt *Runtime) *cobra.Command {
	var (
		layoutStr string
		repo      string
		ref       string
		module    string
		clean     bool
		dryRun    bool
	)

	cmd := &cobra.Command{
		Use:   "new [name]",
		Short: "Initialize a new Servora monolith or micro full-stack project",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = strings.TrimSpace(args[0])
			}

			usedWizard := false
			if rt.Env.NonInteractive {
				var missing []string
				if name == "" {
					missing = append(missing, "<name>")
				}
				if layoutStr == "" && repo == "" {
					missing = append(missing, "--layout")
				}
				if len(missing) > 0 {
					return output.UsageMissingFlags(
						missing,
						"sva new acme-shop --layout monolith --module github.com/acme/acme-shop",
						"missing required arguments or flags in non-interactive mode",
					)
				}
			} else {
				var fields []huh.Field
				if name == "" {
					fields = append(fields, huh.NewInput().
						Title("Project name").
						Placeholder("acme-shop").
						Validate(func(v string) error {
							if strings.TrimSpace(v) == "" {
								return fmt.Errorf("project name is required")
							}
							return nil
						}).
						Value(&name))
				}

				customRepoChoice := false
				if !cmd.Flags().Changed("layout") && !cmd.Flags().Changed("repo") {
					layoutStr = string(project.LayoutMonolith)
					fields = append(fields, huh.NewSelect[string]().
						Title("Architecture layout").
						Options(
							huh.NewOption("Monolith (root backend + web/)", string(project.LayoutMonolith)),
							huh.NewOption("Micro (multi-app app/<service>/{service,web})", string(project.LayoutMicro)),
							huh.NewOption("Custom Git URL or local template directory", "custom"),
						).
						Value(&layoutStr))
				}
				if len(fields) > 0 {
					if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(fields...)); err != nil {
						return err
					}
					usedWizard = true
				}
				if layoutStr == "custom" {
					customRepoChoice = true
					layoutStr = ""
				}

				var step2 []huh.Field
				if customRepoChoice {
					step2 = append(step2, huh.NewInput().
						Title("Template Git URL or local directory").
						Validate(func(v string) error {
							if strings.TrimSpace(v) == "" {
								return fmt.Errorf("template source is required")
							}
							return nil
						}).
						Value(&repo))
				}
				if !cmd.Flags().Changed("module") {
					if module == "" {
						module = filepath.Base(strings.TrimSpace(name))
					}
					step2 = append(step2, huh.NewInput().
						Title("Go module path").
						Value(&module))
				}
				keepExample := !clean
				if !cmd.Flags().Changed("clean") {
					step2 = append(step2, huh.NewConfirm().
						Title("Include runnable TodoList full-stack example?").
						Value(&keepExample))
				}
				if len(step2) > 0 {
					if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(step2...)); err != nil {
						return err
					}
					clean = !keepExample
					usedWizard = true
				}
			}

			var targetDir string
			if filepath.IsAbs(name) {
				targetDir = name
			} else {
				wd, err := rt.workDir()
				if err != nil {
					return output.InternalError("determine working directory", err)
				}
				targetDir = filepath.Join(wd, name)
			}

			var layout project.LayoutKind
			if layoutStr != "" {
				switch project.LayoutKind(strings.ToLower(strings.TrimSpace(layoutStr))) {
				case project.LayoutMonolith:
					layout = project.LayoutMonolith
				case project.LayoutMicro:
					layout = project.LayoutMicro
				default:
					return output.UsageError(fmt.Sprintf("invalid --layout %q (allowed: monolith, micro)", layoutStr))
				}
			}

			res, err := scaffold.BuildNewPlan(cmd.Context(), scaffold.NewOptions{
				Name:      filepath.Base(name),
				TargetDir: targetDir,
				Layout:    layout,
				Repo:      repo,
				Ref:       ref,
				Module:    module,
				Clean:     clean,
				DryRun:    dryRun,
			})
			if err != nil {
				return err
			}

			if usedWizard {
				echoArgs := []string{"new", name}
				if repo != "" {
					echoArgs = append(echoArgs, "--repo", repo)
				} else {
					echoArgs = append(echoArgs, "--layout", string(res.Layout))
				}
				if res.Module != "" {
					echoArgs = append(echoArgs, "--module", res.Module)
				}
				if clean {
					echoArgs = append(echoArgs, "--clean")
				}
				if dryRun {
					echoArgs = append(echoArgs, "--dry-run")
				}
				tui.EchoCommand(rt.Streams.Err, echoArgs...)
			}

			if err := scaffold.ApplyNewPlan(res); err != nil {
				return err
			}

			title := fmt.Sprintf("Created Servora %s project %q", res.Layout, res.Name)
			if dryRun {
				title = fmt.Sprintf("Dry-run plan for Servora %s project %q", res.Layout, res.Name)
			}
			return rt.Printer.Result(res, output.Card{
				Title: title,
				Fields: []output.Field{
					{Key: "Directory", Value: res.TargetDir},
					{Key: "Layout", Value: string(res.Layout)},
					{Key: "Go Module", Value: res.Module},
					{Key: "TS API Package", Value: res.APIPackage},
					{Key: "Mode", Value: cleanLabel(res.Clean)},
					{Key: "Files", Value: fmt.Sprintf("%d planned", len(res.Operations))},
				},
				Notes: []string{
					nextStepsHint(name, res.Layout, res.Clean),
				},
			})
		},
	}

	cmd.Flags().StringVar(&layoutStr, "layout", "", "Project layout (monolith|micro)")
	cmd.Flags().StringVar(&repo, "repo", "", "Custom template Git URL or local directory path")
	cmd.Flags().StringVar(&ref, "ref", "main", "Template Git branch or tag")
	cmd.Flags().StringVar(&module, "module", "", "Go module path (defaults to project short name)")
	cmd.Flags().BoolVar(&clean, "clean", false, "Strip starter TodoList example for a clean skeleton")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview file changes without writing to disk")

	return cmd
}

func cleanLabel(clean bool) string {
	if clean {
		return "clean skeleton (--clean)"
	}
	return "full-stack starter (TodoList)"
}

func nextStepsHint(name string, layout project.LayoutKind, clean bool) string {
	if !clean {
		return fmt.Sprintf("Next steps: cd %s && sva run --watch", name)
	}
	if layout == project.LayoutMicro {
		return fmt.Sprintf("Next steps: cd %s && sva add service <service> && sva gen && sva run --watch", name)
	}
	return fmt.Sprintf("Next steps: cd %s && sva gen && sva run --watch", name)
}
