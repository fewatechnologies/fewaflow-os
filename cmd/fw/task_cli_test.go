package main

import "testing"

func TestParseTaskStartArgs(t *testing.T) {
	tests := []struct {
		name, wantTitle, wantSID string
		args                     []string
	}{
		{name: "standard Claude form", args: []string{"fix dashboard"}, wantTitle: "fix dashboard"},
		{name: "explicit Codex session", args: []string{"--session", "codex-123", "fix dashboard"}, wantTitle: "fix dashboard", wantSID: "codex-123"},
		{name: "missing title", args: []string{"--session", "codex-123"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			title, sid := parseTaskStartArgs(tt.args)
			if title != tt.wantTitle || sid != tt.wantSID {
				t.Fatalf("parseTaskStartArgs(%q) = (%q, %q), want (%q, %q)", tt.args, title, sid, tt.wantTitle, tt.wantSID)
			}
		})
	}
}
