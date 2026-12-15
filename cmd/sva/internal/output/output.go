// Package output handles stdout business rendering, stderr diagnostics, and semantic 0..7 exit codes.
package output

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
	"go.yaml.in/yaml/v3"
)

// Semantic CLI exit codes (0..7).
const (
	ExitOK           = 0
	ExitInternal     = 1
	ExitUsage        = 2
	ExitAuth         = 3
	ExitPrecondition = 4
	ExitNotFound     = 5
	ExitConflict     = 6
	ExitUnavailable  = 7
)

// Format controls stdout payload serialization.
type Format string

const (
	FormatHuman Format = "human"
	FormatJSON  Format = "json"
	FormatYAML  Format = "yaml"
)

// ParseFormat validates the -o/--output format value.
func ParseFormat(raw string) (Format, error) {
	switch Format(strings.ToLower(strings.TrimSpace(raw))) {
	case "", FormatHuman:
		return FormatHuman, nil
	case FormatJSON:
		return FormatJSON, nil
	case FormatYAML:
		return FormatYAML, nil
	default:
		return "", UsageError(fmt.Sprintf("unsupported output format %q (allowed: human, json, yaml)", raw))
	}
}

// Error is a structured CLI error carrying a semantic exit code and recovery hints.
type Error struct {
	ExitCode     int      `json:"exit_code" yaml:"exit_code"`
	Code         string   `json:"code" yaml:"code"`
	Message      string   `json:"error" yaml:"error"`
	MissingFlags []string `json:"missing_flags,omitempty" yaml:"missing_flags,omitempty"`
	Example      string   `json:"example,omitempty" yaml:"example,omitempty"`
	Hint         string   `json:"hint,omitempty" yaml:"hint,omitempty"`
	Cause        error    `json:"-" yaml:"-"`
}

func (e *Error) Error() string {
	return e.Message
}

func (e *Error) Unwrap() error {
	return e.Cause
}

// UsageMissingFlags constructs an exit-code-2 error listing missing required flags and a fix example.
func UsageMissingFlags(flags []string, example, msg string) *Error {
	return &Error{
		ExitCode:     ExitUsage,
		Code:         "MISSING_REQUIRED_FLAGS",
		Message:      msg,
		MissingFlags: flags,
		Example:      example,
	}
}

// UsageError constructs an exit-code-2 validation or argument error.
func UsageError(msg string) *Error {
	return &Error{ExitCode: ExitUsage, Code: "INVALID_ARGUMENT", Message: msg}
}

// PreconditionError constructs an exit-code-4 precondition or safety guard error.
func PreconditionError(msg string) *Error {
	return &Error{ExitCode: ExitPrecondition, Code: "FAILED_PRECONDITION", Message: msg}
}

// NotFoundError constructs an exit-code-5 missing resource error.
func NotFoundError(msg string) *Error {
	return &Error{ExitCode: ExitNotFound, Code: "NOT_FOUND", Message: msg}
}

// ConflictError constructs an exit-code-6 conflict error.
func ConflictError(msg string) *Error {
	return &Error{ExitCode: ExitConflict, Code: "ALREADY_EXISTS", Message: msg}
}

// UnavailableError constructs an exit-code-7 external tool or network error.
func UnavailableError(msg string, cause error) *Error {
	return &Error{ExitCode: ExitUnavailable, Code: "UNAVAILABLE", Message: msg, Cause: cause}
}

// InternalError wraps an unexpected failure as exit code 1.
func InternalError(msg string, cause error) *Error {
	return &Error{ExitCode: ExitInternal, Code: "INTERNAL", Message: msg, Cause: cause}
}

// AsError normalizes any error into a structured *Error.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var ce *Error
	if errors.As(err, &ce) {
		return ce
	}
	return InternalError(err.Error(), err)
}

// ExitCodeOf extracts the semantic 0..7 exit code from err.
func ExitCodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	return AsError(err).ExitCode
}

// Field is a key-value entry in a Human summary card.
type Field struct {
	Key   string
	Value string
}

// Card defines a structured Human view rendered when FormatHuman is selected.
type Card struct {
	Title    string
	Subtitle string
	Fields   []Field
	Headers  []string
	Rows     [][]string
	Notes    []string
}

// Printer separates clean business output (Stdout) from logs and errors (Stderr).
type Printer struct {
	Stdout         io.Writer
	Stderr         io.Writer
	Format         Format
	NonInteractive bool
}

// Result writes the business payload exclusively to Stdout.
func (p *Printer) Result(data any, card Card) error {
	switch p.Format {
	case FormatJSON:
		enc := json.NewEncoder(p.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(data)
	case FormatYAML:
		raw, err := yaml.Marshal(data)
		if err != nil {
			return err
		}
		_, err = p.Stdout.Write(raw)
		return err
	default:
		_, err := io.WriteString(p.Stdout, p.renderHumanCard(card))
		return err
	}
}

// RenderError writes structured or human-friendly errors exclusively to Stderr.
func (p *Printer) RenderError(err error) {
	if err == nil {
		return
	}
	ce := AsError(err)

	if p.Format == FormatJSON || (p.NonInteractive && p.Format != FormatYAML) {
		enc := json.NewEncoder(p.Stderr)
		enc.SetIndent("", "  ")
		_ = enc.Encode(ce)
		return
	}
	if p.Format == FormatYAML {
		if raw, mErr := yaml.Marshal(ce); mErr == nil {
			_, _ = p.Stderr.Write(raw)
			return
		}
	}

	var b strings.Builder
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("9"))
	dimStyle := lipgloss.NewStyle().Faint(true)
	fmt.Fprintf(&b, "%s %s\n", titleStyle.Render("ERROR ["+ce.Code+"]:"), ce.Message)
	if len(ce.MissingFlags) > 0 {
		fmt.Fprintf(&b, "  missing: %s\n", strings.Join(ce.MissingFlags, ", "))
	}
	if ce.Example != "" {
		fmt.Fprintf(&b, "  example: %s\n", dimStyle.Render(ce.Example))
	}
	if ce.Hint != "" {
		fmt.Fprintf(&b, "  hint:    %s\n", ce.Hint)
	}
	_, _ = io.WriteString(p.Stderr, b.String())
}

// Logf writes a diagnostic line exclusively to Stderr.
func (p *Printer) Logf(format string, args ...any) {
	_, _ = fmt.Fprintf(p.Stderr, format+"\n", args...)
}

func (p *Printer) renderHumanCard(card Card) string {
	var b strings.Builder
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	keyStyle := lipgloss.NewStyle().Bold(true)
	dimStyle := lipgloss.NewStyle().Faint(true)

	if card.Title != "" {
		if p.NonInteractive {
			b.WriteString(card.Title + "\n")
		} else {
			b.WriteString(titleStyle.Render(card.Title) + "\n")
		}
	}
	if card.Subtitle != "" {
		if p.NonInteractive {
			b.WriteString(card.Subtitle + "\n")
		} else {
			b.WriteString(dimStyle.Render(card.Subtitle) + "\n")
		}
	}
	if len(card.Fields) > 0 {
		maxKey := 0
		for _, f := range card.Fields {
			if len(f.Key) > maxKey {
				maxKey = len(f.Key)
			}
		}
		for _, f := range card.Fields {
			label := fmt.Sprintf("%-*s", maxKey+1, f.Key+":")
			if !p.NonInteractive {
				label = keyStyle.Render(label)
			}
			fmt.Fprintf(&b, "  %s %s\n", label, f.Value)
		}
	}
	if len(card.Headers) > 0 {
		widths := make([]int, len(card.Headers))
		for i, h := range card.Headers {
			widths[i] = len(h)
		}
		for _, row := range card.Rows {
			for i := 0; i < len(row) && i < len(widths); i++ {
				if len(row[i]) > widths[i] {
					widths[i] = len(row[i])
				}
			}
		}
		b.WriteString("\n")
		writeRow(&b, card.Headers, widths)
		seps := make([]string, len(widths))
		for i, w := range widths {
			seps[i] = strings.Repeat("-", w)
		}
		writeRow(&b, seps, widths)
		for _, row := range card.Rows {
			writeRow(&b, row, widths)
		}
	}
	for _, note := range card.Notes {
		fmt.Fprintf(&b, "\n%s\n", note)
	}
	return b.String()
}

func writeRow(b *strings.Builder, cols []string, widths []int) {
	for i, w := range widths {
		val := ""
		if i < len(cols) {
			val = cols[i]
		}
		if i > 0 {
			b.WriteString("  ")
		}
		fmt.Fprintf(b, "%-*s", w, val)
	}
	b.WriteString("\n")
}
