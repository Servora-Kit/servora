package cli

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/proto"
	"github.com/Servora-Kit/servora/cmd/sva/internal/scaffold"
	"github.com/Servora-Kit/servora/cmd/sva/internal/tui"
	"github.com/spf13/cobra"
)

func newAddCommand(rt *Runtime) *cobra.Command {
	svcCmd := newAddServiceCommand(rt)
	protoCmd := newAddProtoCommand(rt)
	serverCmd := newAddServerCommand(rt)

	cmd := &cobra.Command{
		Use:   "add",
		Short: "Incrementally scaffold backend services, AIP-191 protos, and AST-merged RPC handlers",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if rt.Env.NonInteractive {
				return output.UsageMissingFlags(
					[]string{"<subcommand>"},
					"sva add service order | sva add proto order/v1/order.proto | sva add server proto/order/v1/order.proto",
					"specify a subcommand (service, proto, server) in non-interactive mode",
				)
			}
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}
			layout, _ := project.DetectLayout(rootDir)

			var options []huh.Option[string]
			if layout == project.LayoutMicro {
				options = append(options, huh.NewOption("Backend microservice (service)", "service"))
			}
			options = append(options,
				huh.NewOption("AIP-191 Protobuf contract (proto)", "proto"),
				huh.NewOption("RPC service implementation stub (server)", "server"),
			)

			choice := options[0].Value
			if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(
				huh.NewSelect[string]().
					Title("What would you like to add?").
					Options(options...).
					Value(&choice),
			)); err != nil {
				return err
			}

			switch choice {
			case "service":
				return svcCmd.RunE(svcCmd, nil)
			case "proto":
				return protoCmd.RunE(protoCmd, nil)
			default:
				return serverCmd.RunE(serverCmd, nil)
			}
		},
	}

	cmd.AddCommand(svcCmd, protoCmd, serverCmd)
	return cmd
}

func newAddServiceCommand(rt *Runtime) *cobra.Command {
	var (
		httpPort int
		grpcPort int
		dryRun   bool
	)

	cmd := &cobra.Command{
		Use:   "service [name]",
		Short: "Add a clean backend microservice skeleton under app/<name>/service (micro layout only)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}
			services, layout, err := project.DiscoverServices(rootDir)
			if err != nil {
				return err
			}
			if layout != project.LayoutMicro {
				return output.PreconditionError("`sva add service` is only supported in micro layout repositories")
			}

			name := ""
			if len(args) == 1 {
				name = strings.TrimSpace(args[0])
			}
			suggestedHTTP, suggestedGRPC := project.SuggestNextPorts(services)

			usedWizard := false
			if rt.Env.NonInteractive {
				if name == "" {
					return output.UsageMissingFlags(
						[]string{"<name>"},
						fmt.Sprintf("sva add service order --http-port %d --grpc-port %d", suggestedHTTP, suggestedGRPC),
						"missing required service name in non-interactive mode",
					)
				}
			} else {
				httpStr := strconv.Itoa(suggestedHTTP)
				grpcStr := strconv.Itoa(suggestedGRPC)
				if cmd.Flags().Changed("http-port") && httpPort > 0 {
					httpStr = strconv.Itoa(httpPort)
				}
				if cmd.Flags().Changed("grpc-port") && grpcPort > 0 {
					grpcStr = strconv.Itoa(grpcPort)
				}

				var fields []huh.Field
				if name == "" {
					fields = append(fields, huh.NewInput().
						Title("Service name").
						Placeholder("order").
						Validate(func(v string) error {
							if strings.TrimSpace(v) == "" {
								return fmt.Errorf("service name is required")
							}
							return nil
						}).
						Value(&name))
				}
				if !cmd.Flags().Changed("http-port") {
					fields = append(fields, huh.NewInput().
						Title(fmt.Sprintf("HTTP port (auto-suggested non-conflicting: %d)", suggestedHTTP)).
						Value(&httpStr).
						Validate(validatePortString))
				}
				if !cmd.Flags().Changed("grpc-port") {
					fields = append(fields, huh.NewInput().
						Title(fmt.Sprintf("gRPC port (auto-suggested non-conflicting: %d)", suggestedGRPC)).
						Value(&grpcStr).
						Validate(validatePortString))
				}
				if len(fields) > 0 {
					if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(fields...)); err != nil {
						return err
					}
					httpPort, _ = strconv.Atoi(strings.TrimSpace(httpStr))
					grpcPort, _ = strconv.Atoi(strings.TrimSpace(grpcStr))
					usedWizard = true
				}
			}

			res, err := scaffold.BuildAddServicePlan(scaffold.AddServiceOptions{
				RootDir:  rootDir,
				Name:     name,
				HTTPPort: httpPort,
				GRPCPort: grpcPort,
				DryRun:   dryRun,
			})
			if err != nil {
				return err
			}

			if usedWizard {
				echoArgs := []string{
					"add", "service", res.Service,
					"--http-port", strconv.Itoa(res.HTTPPort),
					"--grpc-port", strconv.Itoa(res.GRPCPort),
				}
				if dryRun {
					echoArgs = append(echoArgs, "--dry-run")
				}
				tui.EchoCommand(rt.Streams.Err, echoArgs...)
			}

			if err := scaffold.ApplyAddServicePlan(res); err != nil {
				return err
			}

			title := fmt.Sprintf("Added microservice %q", res.Service)
			if dryRun {
				title = fmt.Sprintf("Dry-run plan for microservice %q", res.Service)
			}
			return rt.Printer.Result(res, output.Card{
				Title: title,
				Fields: []output.Field{
					{Key: "Directory", Value: res.RelDir},
					{Key: "HTTP Port", Value: strconv.Itoa(res.HTTPPort)},
					{Key: "gRPC Port", Value: strconv.Itoa(res.GRPCPort)},
					{Key: "Operations", Value: fmt.Sprintf("%d file(s)", len(res.Operations))},
				},
			})
		},
	}

	cmd.Flags().IntVar(&httpPort, "http-port", 0, "HTTP listen port (defaults to next unused port from 8000)")
	cmd.Flags().IntVar(&grpcPort, "grpc-port", 0, "gRPC listen port (defaults to next unused port from 9000)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview file changes without writing to disk")

	return cmd
}

func newAddProtoCommand(rt *Runtime) *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "proto [path]",
		Short: "Generate an AIP-191 source .proto file under proto/",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}

			protoPath := ""
			if len(args) == 1 {
				protoPath = strings.TrimSpace(args[0])
			}

			usedWizard := false
			if protoPath == "" {
				if rt.Env.NonInteractive {
					return output.UsageMissingFlags(
						[]string{"<path>"},
						"sva add proto order/v1/order.proto",
						"missing required proto path in non-interactive mode",
					)
				}
				services, layout, _ := project.DiscoverServices(rootDir)
				domainPrefix := ""
				if layout == project.LayoutMicro {
					opts := make([]huh.Option[string], 0, len(services)+1)
					for _, svc := range services {
						opts = append(opts, huh.NewOption("app/"+svc.Name, "app/"+svc.Name))
					}
					opts = append(opts, huh.NewOption("Custom / shared domain", ""))
					domainPrefix = opts[0].Value
					if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(
						huh.NewSelect[string]().
							Title("Target domain prefix").
							Options(opts...).
							Value(&domainPrefix),
					)); err != nil {
						return err
					}
				}

				resourceName := ""
				version := "v1"
				if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(
					huh.NewInput().
						Title("Resource name").
						Placeholder("order").
						Validate(func(v string) error {
							if strings.TrimSpace(v) == "" {
								return fmt.Errorf("resource name is required")
							}
							return nil
						}).
						Value(&resourceName),
					huh.NewInput().
						Title("API version").
						Value(&version),
				)); err != nil {
					return err
				}
				resourceName = strings.TrimSuffix(strings.TrimSpace(resourceName), ".proto")
				version = strings.TrimSpace(version)
				if version == "" {
					version = "v1"
				}
				if domainPrefix != "" {
					protoPath = fmt.Sprintf("%s/%s/%s.proto", domainPrefix, version, resourceName)
				} else {
					protoPath = fmt.Sprintf("%s/%s/%s.proto", resourceName, version, resourceName)
				}
				usedWizard = true
			}

			res, err := proto.BuildAddProtoPlan(proto.AddProtoOptions{
				RootDir: rootDir,
				Path:    protoPath,
				DryRun:  dryRun,
			})
			if err != nil {
				return err
			}

			if usedWizard {
				echoArgs := []string{"add", "proto", strings.TrimPrefix(res.Path, "proto/")}
				if dryRun {
					echoArgs = append(echoArgs, "--dry-run")
				}
				tui.EchoCommand(rt.Streams.Err, echoArgs...)
			}

			if err := proto.ApplyAddProtoPlan(res); err != nil {
				return err
			}

			title := fmt.Sprintf("Generated proto %s", res.Path)
			if dryRun {
				title = fmt.Sprintf("Dry-run plan for proto %s", res.Path)
			}
			return rt.Printer.Result(res, output.Card{
				Title: title,
				Fields: []output.Field{
					{Key: "File", Value: res.Path},
					{Key: "Package", Value: res.Package},
					{Key: "Go Package", Value: res.GoPackage},
				},
			})
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview file changes without writing to disk")
	return cmd
}

func newAddServerCommand(rt *Runtime) *cobra.Command {
	var (
		serviceName string
		targetDir   string
		dryRun      bool
	)

	cmd := &cobra.Command{
		Use:   "server [proto]",
		Short: "Generate or incrementally AST-append missing RPC handler stubs from a .proto file",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rootDir, err := rt.workDir()
			if err != nil {
				return output.InternalError("determine working directory", err)
			}

			protoPath := ""
			if len(args) == 1 {
				protoPath = strings.TrimSpace(args[0])
			}

			usedWizard := false
			if protoPath == "" {
				if rt.Env.NonInteractive {
					return output.UsageMissingFlags(
						[]string{"<proto>"},
						"sva add server proto/order/v1/order.proto",
						"missing required proto file path in non-interactive mode",
					)
				}
				candidates, sErr := proto.ScanServiceProtos(rootDir)
				if sErr != nil {
					return sErr
				}
				if len(candidates) == 0 {
					return output.NotFoundError("no .proto files with service declarations found under proto/")
				}
				options := make([]huh.Option[string], 0, len(candidates))
				for _, c := range candidates {
					svcNames := make([]string, 0, len(c.Services))
					for _, s := range c.Services {
						svcNames = append(svcNames, s.Name)
					}
					label := fmt.Sprintf("%s (%s)", c.RelPath, strings.Join(svcNames, ", "))
					options = append(options, huh.NewOption(label, c.RelPath))
				}
				protoPath = candidates[0].RelPath
				if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(
					huh.NewSelect[string]().
						Title("Select source .proto file").
						Options(options...).
						Value(&protoPath),
				)); err != nil {
					return err
				}
				usedWizard = true
			}

			// In interactive micro workspaces, prompt for target service when path cannot disambiguate.
			if !rt.Env.NonInteractive && serviceName == "" && targetDir == "" {
				_, resolved, rErr := proto.ResolveServerTargetDir(rootDir, protoPath, "", "")
				if rErr != nil {
					return rErr
				}
				if !resolved {
					services, _, dErr := project.DiscoverServices(rootDir)
					if dErr != nil {
						return dErr
					}
					if len(services) == 0 {
						return output.PreconditionError("no microservices found under app/; run `sva add service <name>` first")
					}
					options := make([]huh.Option[string], 0, len(services))
					for _, svc := range services {
						options = append(options, huh.NewOption(svc.Name+" ("+svc.RelDir+")", svc.Name))
					}
					serviceName = services[0].Name
					if err := tui.RunForm(cmd.Context(), rt.formIO(), huh.NewGroup(
						huh.NewSelect[string]().
							Title("Select target microservice").
							Options(options...).
							Value(&serviceName),
					)); err != nil {
						return err
					}
					usedWizard = true
				}
			}

			res, err := proto.BuildAddServerPlan(proto.AddServerOptions{
				RootDir:   rootDir,
				ProtoPath: protoPath,
				Service:   serviceName,
				TargetDir: targetDir,
				DryRun:    dryRun,
			})
			if err != nil {
				return err
			}

			if usedWizard {
				echoArgs := []string{"add", "server", res.ProtoPath}
				if serviceName != "" {
					echoArgs = append(echoArgs, "--service", serviceName)
				}
				if targetDir != "" {
					echoArgs = append(echoArgs, "--target", targetDir)
				}
				if dryRun {
					echoArgs = append(echoArgs, "--dry-run")
				}
				tui.EchoCommand(rt.Streams.Err, echoArgs...)
			}

			if err := proto.ApplyAddServerPlan(res); err != nil {
				return err
			}

			title := fmt.Sprintf("Synced %d RPC stub(s) into %s", len(res.AddedMethods), res.TargetDir)
			if len(res.AddedMethods) == 0 {
				title = fmt.Sprintf("All RPC methods already implemented in %s", res.TargetDir)
			}
			return rt.Printer.Result(res, output.Card{
				Title: title,
				Fields: []output.Field{
					{Key: "Proto", Value: res.ProtoPath},
					{Key: "Target Dir", Value: res.TargetDir},
					{Key: "Added Methods", Value: strings.Join(res.AddedMethods, ", ")},
				},
			})
		},
	}

	cmd.Flags().StringVar(&serviceName, "service", "", "Target microservice name in micro layout")
	cmd.Flags().StringVar(&targetDir, "target", "", "Explicit target Go directory for service handlers")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview file changes without writing to disk")

	return cmd
}

func validatePortString(raw string) error {
	p, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("port must be an integer between 1 and 65535")
	}
	return nil
}
