// Package agent detects non-interactive shells, CI environments, and AI coding agent hosts.
package agent

import (
	"os"
	"strings"

	"golang.org/x/term"
)

var agentEnvVars = []struct {
	env  string
	name string
}{
	{env: "ANTIGRAVITY_AGENT", name: "antigravity"},
	{env: "CLAUDECODE", name: "claude-code"},
	{env: "CLAUDE_CODE_SESSION_ID", name: "claude-code"},
	{env: "CODEX_SANDBOX", name: "codex"},
	{env: "CODEX_THREAD_ID", name: "codex"},
	{env: "CURSOR_AGENT", name: "cursor"},
	{env: "AIDER", name: "aider"},
}

// Env captures the detected interactivity mode for the current invocation.
type Env struct {
	NonInteractive bool   `json:"non_interactive" yaml:"non_interactive"`
	Reason         string `json:"reason,omitempty" yaml:"reason,omitempty"`
	AgentName      string `json:"agent_name,omitempty" yaml:"agent_name,omitempty"`
}

// Detect probes flags, environment variables, and standard stream TTY state.
func Detect(forceNonInteractive bool, stdin, stdout *os.File) Env {
	stdinTTY := stdin != nil && term.IsTerminal(int(stdin.Fd()))
	stdoutTTY := stdout != nil && term.IsTerminal(int(stdout.Fd()))
	return DetectWith(forceNonInteractive, stdinTTY, stdoutTTY, os.Getenv)
}

// DetectWith evaluates interactivity using explicit TTY state and env lookup.
func DetectWith(forceNonInteractive, stdinTTY, stdoutTTY bool, getenv func(string) string) Env {
	if forceNonInteractive {
		return Env{NonInteractive: true, Reason: "flag:--non-interactive"}
	}
	if isTruthy(getenv("CI")) {
		return Env{NonInteractive: true, Reason: "env:CI"}
	}
	if strings.EqualFold(strings.TrimSpace(getenv("TERM")), "dumb") {
		return Env{NonInteractive: true, Reason: "env:TERM=dumb"}
	}
	for _, candidate := range agentEnvVars {
		if strings.TrimSpace(getenv(candidate.env)) != "" {
			return Env{
				NonInteractive: true,
				Reason:         "agent:" + candidate.env,
				AgentName:      candidate.name,
			}
		}
	}
	if !stdinTTY || !stdoutTTY {
		return Env{NonInteractive: true, Reason: "non-tty"}
	}
	return Env{}
}

func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
