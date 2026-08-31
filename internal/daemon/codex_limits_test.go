package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func percent(v float64) *float64 { return &v }

func TestCodexSnapshotMapsShortAndWeeklyWindows(t *testing.T) {
	report := codexLimitReport{
		At:        time.Date(2026, 8, 13, 10, 0, 0, 0, time.UTC),
		Plan:      "pro",
		Primary:   &codexLimitWindow{UsedPercent: percent(42), WindowMinutes: 10080, ResetsAt: 1787201803},
		Secondary: &codexLimitWindow{UsedPercent: percent(8), WindowMinutes: 300, ResetsAt: 1786600000},
	}
	snap := codexSnapshot(report, report.At.Add(time.Minute))
	if !snap.OK || snap.Current == nil || *snap.Current != 8 || snap.Weekly == nil || *snap.Weekly != 42 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.CurrentWindowMinutes != 300 || snap.WeeklyWindowMinutes != 10080 {
		t.Errorf("window lengths = %d/%d, want 300/10080", snap.CurrentWindowMinutes, snap.WeeklyWindowMinutes)
	}
	if snap.CurrentResets != 1786600000000 || snap.WeeklyResets != 1787201803000 {
		t.Errorf("resets = %d/%d", snap.CurrentResets, snap.WeeklyResets)
	}
}

func TestCodexSnapshotKeepsMissingCurrentHonest(t *testing.T) {
	report := codexLimitReport{
		At:      time.Date(2026, 8, 13, 10, 0, 0, 0, time.UTC),
		Primary: &codexLimitWindow{UsedPercent: percent(9), WindowMinutes: 10080, ResetsAt: 1787201803},
	}
	snap := codexSnapshot(report, report.At)
	if !snap.OK || snap.Current != nil || snap.Weekly == nil || *snap.Weekly != 9 {
		t.Fatalf("weekly-only report must not fabricate a current value: %+v", snap)
	}
}

func TestCodexLimitReportLine(t *testing.T) {
	line := []byte(`{"timestamp":"2026-08-13T10:30:24.639Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":9,"window_minutes":10080,"resets_at":1787201803},"secondary":null,"plan_type":"pro"}}}`)
	report, ok := codexLimitReportLine(line)
	if !ok || report.Primary == nil || *report.Primary.UsedPercent != 9 || report.Primary.WindowMinutes != 10080 || report.Plan != "pro" {
		t.Fatalf("report = %+v, ok=%v", report, ok)
	}
}

func TestLatestCodexLimitReportSelectsNewestReport(t *testing.T) {
	dir := t.TempDir()
	older := `{"timestamp":"2026-08-13T10:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":3,"window_minutes":10080,"resets_at":1787201803}}}}` + "\n"
	newer := `{"timestamp":"2026-08-13T11:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":7,"window_minutes":10080,"resets_at":1787201803}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "older.jsonl"), []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "newer.jsonl"), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	report, ok := latestCodexLimitReport(dir)
	if !ok || report.Primary == nil || *report.Primary.UsedPercent != 7 {
		t.Fatalf("latest report = %+v, ok=%v", report, ok)
	}
}

func TestCodexWeeklyUsageLast24hUsesProviderPercentageHistory(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	older := `{"timestamp":"` + now.Add(-25*time.Hour).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":42,"window_minutes":10080,"resets_at":1787201803}}}}` + "\n"
	newer := `{"timestamp":"` + now.Add(-time.Hour).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":49.5,"window_minutes":10080,"resets_at":1787201803}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "limits.jsonl"), []byte(older+newer), 0o600); err != nil {
		t.Fatal(err)
	}
	used, ok := codexWeeklyUsageLast24h(dir, now)
	if !ok || used != 7.5 {
		t.Fatalf("used=%v ok=%v, want 7.5/true", used, ok)
	}
}
