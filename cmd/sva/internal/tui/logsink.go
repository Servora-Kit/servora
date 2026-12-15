package tui

import (
	"fmt"
	"io"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
	"github.com/Servora-Kit/servora/cmd/sva/internal/runner"
)

var servicePalette = []string{
	"39",  // cyan-blue
	"42",  // green
	"213", // magenta-pink
	"220", // gold
	"141", // purple
	"209", // coral
}

// NewInlineLogSink creates a thread-safe inline stderr renderer with aligned, color-coded [service] prefixes.
// It never enters Alternate Screen so terminal scrollback and stack-trace copy remain native.
func NewInlineLogSink(errOut io.Writer, serviceNames []string, plain bool) runner.EventSink {
	maxLen := 0
	colors := make(map[string]string, len(serviceNames))
	for i, name := range serviceNames {
		if len(name) > maxLen {
			maxLen = len(name)
		}
		colors[name] = servicePalette[i%len(servicePalette)]
	}

	var mu sync.Mutex
	return func(ev runner.Event) {
		mu.Lock()
		defer mu.Unlock()

		padded := fmt.Sprintf("[%s]%s", ev.Service, strings.Repeat(" ", max(0, maxLen-len(ev.Service))))
		prefix := padded
		if !plain {
			c := colors[ev.Service]
			if c == "" {
				c = servicePalette[0]
			}
			prefix = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(c)).Render(padded)
		}

		line := ev.Line
		if ev.Stream == "status" {
			line = formatStatusLine(ev.State, ev.Line, plain)
		}

		for _, part := range strings.Split(strings.TrimRight(line, "\n"), "\n") {
			_, _ = fmt.Fprintf(errOut, "%s %s\n", prefix, part)
		}
	}
}

func formatStatusLine(state runner.ServiceState, text string, plain bool) string {
	switch state {
	case runner.StateRunning:
		if plain {
			return "OK " + text
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Render("✓ " + text)
	case runner.StateCompileError, runner.StateExited:
		if plain {
			return "ERR " + text
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Render("✗ " + text)
	default:
		if plain {
			return ".. " + text
		}
		return lipgloss.NewStyle().Faint(true).Render("• " + text)
	}
}
