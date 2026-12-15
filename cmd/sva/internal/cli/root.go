// Package cli wires Cobra command factories, progressive TUI prompts, and Agent-DX output routing.
package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"charm.land/fang/v2"
	"charm.land/log/v2"
	"github.com/Servora-Kit/servora/cmd/sva/internal/agent"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/tui"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Streams decouples CLI execution from process globals for deterministic testing.
type Streams struct {
	In          io.Reader
	Out         io.Writer
	Err         io.Writer
	Getenv      func(string) string
	IsStdinTTY  bool
	IsStdoutTTY bool
	WorkDir     string
	Accessible  bool
}

// DefaultStreams returns OS-backed streams for normal CLI execution.
func DefaultStreams() Streams {
	return Streams{
		In:          os.Stdin,
		Out:         os.Stdout,
		Err:         os.Stderr,
		Getenv:      os.Getenv,
		IsStdinTTY:  term.IsTerminal(int(os.Stdin.Fd())),
		IsStdoutTTY: term.IsTerminal(int(os.Stdout.Fd())),
	}
}

// Runtime holds per-invocation global flags, interactivity state, and printers.
type Runtime struct {
	Streams        Streams
	OutputFormat   string
	NonInteractive bool
	Env            agent.Env
	Printer        *output.Printer
	Logger         *log.Logger
}

func (r *Runtime) workDir() (string, error) {
	if r.Streams.WorkDir != "" {
		return r.Streams.WorkDir, nil
	}
	return os.Getwd()
}

func (r *Runtime) formIO() tui.FormIO {
	return tui.FormIO{
		In:         r.Streams.In,
		ErrOut:     r.Streams.Err,
		Accessible: r.Streams.Accessible,
	}
}

func (r *Runtime) init(cmd *cobra.Command) error {
	format, err := output.ParseFormat(r.OutputFormat)
	if err != nil {
		return err
	}
	getenv := r.Streams.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	r.Env = agent.DetectWith(r.NonInteractive, r.Streams.IsStdinTTY, r.Streams.IsStdoutTTY, getenv)
	r.Printer = &output.Printer{
		Stdout:         r.Streams.Out,
		Stderr:         r.Streams.Err,
		Format:         format,
		NonInteractive: r.Env.NonInteractive,
	}
	r.Logger = log.NewWithOptions(r.Streams.Err, log.Options{
		Prefix: "sva",
	})
	cmd.SetIn(r.Streams.In)
	cmd.SetOut(r.Streams.Out)
	cmd.SetErr(r.Streams.Err)
	return nil
}

// NewRootCommand builds the init-free Cobra root command tree.
func NewRootCommand(streams Streams) (*cobra.Command, *Runtime) {
	rt := &Runtime{
		Streams:      streams,
		OutputFormat: string(output.FormatHuman),
	}

	root := &cobra.Command{
		Use:           "sva",
		Short:         "Servora developer CLI for scaffolding, codegen, builds, hot reload, and upgrades",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return rt.init(cmd)
		},
	}

	root.PersistentFlags().StringVarP(&rt.OutputFormat, "output", "o", string(output.FormatHuman), "Output format (human|json|yaml)")
	root.PersistentFlags().BoolVar(&rt.NonInteractive, "non-interactive", false, "Disable interactive prompts and animations")

	root.SetIn(streams.In)
	root.SetOut(streams.Out)
	root.SetErr(streams.Err)

	root.AddCommand(
		newNewCommand(rt),
		newAddCommand(rt),
		newGenCommand(rt),
		newBuildCommand(rt),
		newRunCommand(rt),
		newDoctorCommand(rt),
		newUpgradeCommand(rt),
	)

	return root, rt
}

// Execute runs the CLI with fang v2 styling and returns a semantic 0..7 exit code.
func Execute(ctx context.Context, streams Streams, args []string, version, commit string) int {
	root, rt := NewRootCommand(streams)
	if args != nil {
		root.SetArgs(args)
	}

	err := fang.Execute(
		ctx,
		root,
		fang.WithVersion(version),
		fang.WithCommit(commit),
		fang.WithErrorHandler(func(_ io.Writer, _ fang.Styles, _ error) {}),
	)
	if err == nil {
		return output.ExitOK
	}

	err = normalizeCobraError(err)
	if rt.Printer == nil {
		_ = rt.init(root)
	}
	rt.Printer.RenderError(err)
	return output.ExitCodeOf(err)
}

func normalizeCobraError(err error) error {
	var ce *output.Error
	if errors.As(err, &ce) {
		return ce
	}
	msg := err.Error()
	if strings.Contains(msg, "unknown flag") ||
		strings.Contains(msg, "unknown shorthand flag") ||
		strings.Contains(msg, "unknown command") ||
		strings.Contains(msg, "requires at least") ||
		strings.Contains(msg, "accepts ") ||
		strings.Contains(msg, "flag needs an argument") {
		return output.UsageError(msg)
	}
	return err
}
