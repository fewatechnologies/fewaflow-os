package daemon

import (
	"testing"
	"time"
)

func TestActivityStreakStates(t *testing.T) {
	today := time.Date(2026, time.August, 31, 12, 0, 0, 0, time.Local)
	rows := func(days ...string) []map[string]any {
		out := make([]map[string]any, 0, len(days))
		for _, day := range days {
			out = append(out, map[string]any{"d": day, "count": int64(1)})
		}
		return out
	}

	tests := []struct {
		name  string
		days  []map[string]any
		count int
		state string
	}{
		{"three active days", rows("2026-08-31", "2026-08-30", "2026-08-29"), 3, "active"},
		{"one missed day freezes", rows("2026-08-30", "2026-08-29"), 2, "frozen"},
		{"two missed days reset", rows("2026-08-29", "2026-08-28"), 0, "reset"},
		{"resuming after freeze continues", rows("2026-08-31", "2026-08-29", "2026-08-28"), 3, "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := calculateActivityStreak(tt.days, nil, nil, today)
			if got.Count != tt.count || got.State != tt.state {
				t.Fatalf("streak = %+v, want count=%d state=%q", got, tt.count, tt.state)
			}
		})
	}
}

func TestActivityStreakCountsTokensAndCommits(t *testing.T) {
	today := time.Date(2026, time.August, 31, 12, 0, 0, 0, time.Local)
	usage := []map[string]any{{"d": "2026-08-31", "tok": int64(10)}}
	commits := []map[string]any{{"d": "2026-08-30", "count": 1}}
	got := calculateActivityStreak(nil, usage, commits, today)
	if got.Count != 2 || got.State != "active" {
		t.Fatalf("streak = %+v, want combined token and commit activity", got)
	}
}
