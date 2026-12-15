package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDetectWith(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		force     bool
		stdinTTY  bool
		stdoutTTY bool
		env       map[string]string
		wantNI    bool
		wantAgent string
	}{
		{
			name:      "interactive tty",
			stdinTTY:  true,
			stdoutTTY: true,
			wantNI:    false,
		},
		{
			name:      "explicit flag",
			force:     true,
			stdinTTY:  true,
			stdoutTTY: true,
			wantNI:    true,
		},
		{
			name:      "ci env",
			stdinTTY:  true,
			stdoutTTY: true,
			env:       map[string]string{"CI": "true"},
			wantNI:    true,
		},
		{
			name:      "dumb term",
			stdinTTY:  true,
			stdoutTTY: true,
			env:       map[string]string{"TERM": "dumb"},
			wantNI:    true,
		},
		{
			name:      "antigravity agent",
			stdinTTY:  true,
			stdoutTTY: true,
			env:       map[string]string{"ANTIGRAVITY_AGENT": "1"},
			wantNI:    true,
			wantAgent: "antigravity",
		},
		{
			name:      "claude code",
			stdinTTY:  true,
			stdoutTTY: true,
			env:       map[string]string{"CLAUDECODE": "1"},
			wantNI:    true,
			wantAgent: "claude-code",
		},
		{
			name:      "non tty pipe",
			stdinTTY:  false,
			stdoutTTY: true,
			wantNI:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := DetectWith(tc.force, tc.stdinTTY, tc.stdoutTTY, func(k string) string {
				return tc.env[k]
			})
			require.Equal(t, tc.wantNI, got.NonInteractive)
			require.Equal(t, tc.wantAgent, got.AgentName)
		})
	}
}
