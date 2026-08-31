package sessionstart

import (
	"strings"
	"testing"
)

func TestRegisteredContextLineForCodexExplainsAutomaticTracking(t *testing.T) {
	line := registeredContextLine("codex", "codex-session-123", nil)
	if !strings.Contains(line, "tracked automatically") || !strings.Contains(line, "request changes: <reason>") || strings.Contains(line, "fw task start") {
		t.Fatalf("Codex context %q does not explain automatic tracking", line)
	}
}

func TestRegisteredContextLineForClaudeExplainsAutomaticTracking(t *testing.T) {
	line := registeredContextLine("claude", "claude-session-123", nil)
	if !strings.Contains(line, "tracked automatically") || !strings.Contains(line, "request changes: <reason>") || strings.Contains(line, "/fw-start") {
		t.Fatalf("Claude context %q does not explain automatic tracking", line)
	}
}
