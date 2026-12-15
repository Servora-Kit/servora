// Package tui provides Charmbracelet v2 progressive huh forms and stderr command echo helpers.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
)

// FormIO configures explicit streams for huh forms so stdout is never polluted.
type FormIO struct {
	In         io.Reader
	ErrOut     io.Writer
	Accessible bool
}

// RunForm executes one or more huh groups bound strictly to FormIO.In and FormIO.ErrOut.
func RunForm(ctx context.Context, fio FormIO, groups ...*huh.Group) error {
	if len(groups) == 0 {
		return nil
	}
	form := huh.NewForm(groups...).
		WithInput(fio.In).
		WithOutput(fio.ErrOut)
	if fio.Accessible {
		form = form.WithAccessible(true)
	}
	if err := form.RunWithContext(ctx); err != nil {
		if errors.Is(err, huh.ErrUserAborted) {
			return output.PreconditionError("interactive prompt cancelled by user")
		}
		return output.InternalError("run interactive form", err)
	}
	return nil
}

// EchoCommand writes the equivalent single-line CLI command to stderr after wizard completion.
func EchoCommand(errOut io.Writer, args ...string) {
	line := FormatEquivalentCommand(args...)
	dim := lipgloss.NewStyle().Faint(true)
	_, _ = fmt.Fprintf(errOut, "%s\n", dim.Render("→ "+line))
}

// FormatEquivalentCommand formats an equivalent single-line sva CLI invocation.
func FormatEquivalentCommand(args ...string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, "sva")
	for _, arg := range args {
		if arg == "" {
			continue
		}
		parts = append(parts, shellQuoteIfNeeded(arg))
	}
	return strings.Join(parts, " ")
}

func shellQuoteIfNeeded(s string) string {
	if strings.ContainsAny(s, " \t\n\"'$") {
		return fmt.Sprintf("%q", s)
	}
	return s
}
