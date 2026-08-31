package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRefreshDailyPopulatesByModel verifies refreshDaily's existing JSONL scan
// also rolls usage up per-model (not just per-day), and that snapshot() hands
// that rollup back as its 6th return value. No fixture helper for a fake
// ~/.claude/projects tree exists yet elsewhere in this package (limits_test.go
// fakes ~/.claude/.credentials.json, a different file) — build the transcript
// dir directly here, same shape refreshDaily's WalkDir expects.
func TestRefreshDailyPopulatesByModel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	projDir := filepath.Join(dir, ".claude", "projects", "p1")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"assistant","message":{"model":"claude-sonnet-5","usage":{"input_tokens":100,"output_tokens":50}},"timestamp":"2026-07-30T10:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "session.jsonl"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	tel := newTelemetry()
	tel.refreshDaily()

	_, _, _, _, _, _, byModel, _ := tel.snapshot()
	if len(byModel) != 1 {
		t.Fatalf("byModel=%+v, want exactly one model entry", byModel)
	}
	if byModel[0]["model"] != "claude-sonnet-5" {
		t.Fatalf("byModel[0][model]=%v, want claude-sonnet-5", byModel[0]["model"])
	}
	tok, _ := byModel[0]["tok"].(int64)
	if tok != 150 {
		t.Fatalf("byModel[0][tok]=%v, want 150", byModel[0]["tok"])
	}
}

func TestRefreshDailyIncludesCodexTurnDeltasAndUnpricedTokens(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	codexDir := filepath.Join(dir, ".codex", "sessions", "2026", "08", "13")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"timestamp":"2026-08-13T09:00:00Z","type":"turn_context","payload":{"model":"gpt-5.6-terra"}}`,
		`{"timestamp":"2026-08-13T09:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":999999,"output_tokens":999999},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":400,"cache_write_input_tokens":100,"output_tokens":50}}}}`,
		`{"timestamp":"2026-08-13T09:02:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1999999,"output_tokens":1999999},"last_token_usage":{"input_tokens":2000,"cached_input_tokens":1000,"cache_write_input_tokens":0,"output_tokens":100}}}}`,
		`{"timestamp":"2026-08-13T09:03:00Z","type":"turn_context","payload":{"model":"gpt-future-unpriced"}}`,
		`{"timestamp":"2026-08-13T09:04:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":25,"output_tokens":5}}}}`,
	}
	if err := os.WriteFile(filepath.Join(codexDir, "rollout.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tel := newTelemetry()
	tel.refreshDaily()
	daily, _, _, _, _, _, byModel, _ := tel.snapshot()
	if len(daily) != 1 {
		t.Fatalf("daily=%+v, want one day", daily)
	}
	if daily[0]["tok"] != int64(3180) || daily[0]["unpriced_tok"] != int64(30) {
		t.Fatalf("daily=%+v, want per-call deltas and 30 unpriced tokens", daily[0])
	}
	foundTerra := false
	for _, row := range byModel {
		if row["model"] == "gpt-5.6-terra" {
			foundTerra = row["tok"] == int64(3150) && row["unpriced_tok"] == int64(0) && row["usd"].(float64) > 0
		}
	}
	if !foundTerra {
		t.Fatalf("byModel=%+v, want priced gpt-5.6-terra rollup", byModel)
	}
}

func TestCommitCountsFromLogUsesLocalCalendarDays(t *testing.T) {
	loc := time.FixedZone("NPT", 5*60*60+45*60)
	start := time.Date(2026, time.August, 29, 0, 0, 0, 0, loc)
	end := start.AddDate(0, 0, 3)
	log := "2026-08-28T18:30:00Z\n2026-08-30T10:00:00Z\nnot-a-date\n2026-09-01T18:30:00Z\n"
	counts := commitCountsFromLog(log, start, end)
	if counts["2026-08-29"] != 1 || counts["2026-08-30"] != 1 || len(counts) != 2 {
		t.Fatalf("counts=%+v, want Aug 29 and Aug 30 only", counts)
	}
}

func TestActivityWindowsUseDaemonLocalCalendar(t *testing.T) {
	loc := time.FixedZone("NPT", 5*60*60+45*60)
	now := time.Date(2026, time.August, 31, 0, 15, 0, 0, loc) // Monday
	windows := activityWindows(now)
	if windows["today"] != "2026-08-31" || windows["week_start"] != "2026-08-31" || windows["month_start"] != "2026-08-01" {
		t.Fatalf("activity windows = %#v", windows)
	}
}

func TestModelUsagePeriodsUseCalendarToDateWindows(t *testing.T) {
	now := time.Date(2026, time.August, 20, 12, 0, 0, 0, time.Local) // Thursday
	periods := modelUsagePeriods(map[string]map[string]dayUsage{
		"gpt-5.6-terra": {
			"2026-08-20": {Tok: 10},
			"2026-08-18": {Tok: 20},
			"2026-08-02": {Tok: 30},
			"2026-07-31": {Tok: 40},
		},
	}, now)
	if len(periods) != 1 || periods[0]["today"] != int64(10) || periods[0]["week"] != int64(30) || periods[0]["month"] != int64(60) {
		t.Fatalf("periods=%+v", periods)
	}
}

func TestScanCodexUsageFileSkipsOversizedMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	large := `{"timestamp":"2026-08-13T08:59:00Z","type":"session_meta","payload":{"text":"` + strings.Repeat("x", 600*1024) + `"}}`
	turn := `{"timestamp":"2026-08-13T09:00:00Z","type":"turn_context","payload":{"model":"gpt-5.6-sol","text":"` + strings.Repeat("y", 300*1024) + `"}}`
	usageLine := `{"timestamp":"2026-08-13T09:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100,"cached_input_tokens":20,"output_tokens":10}}}}`
	if err := os.WriteFile(path, []byte(large+"\n"+turn+"\n"+usageLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotModel string
	var got usage
	scanCodexUsageFile(path, func(_ string, model string, _ time.Time, u usage) {
		gotModel, got = model, u
	})
	if gotModel != "gpt-5.6-sol" || got.total() != 110 {
		t.Fatalf("model=%q usage=%+v", gotModel, got)
	}
}

func TestCodexReasoningEffortReadsCurrentSessionSettings(t *testing.T) {
	line := []byte(`{"payload":{"thread_settings":{"collaboration_mode":{"settings":{"reasoning_effort":"high"}}}}}`)
	effort, ok := codexReasoningEffort(line)
	if !ok || effort != "high" {
		t.Fatalf("effort=%q ok=%v, want high/true", effort, ok)
	}
}
