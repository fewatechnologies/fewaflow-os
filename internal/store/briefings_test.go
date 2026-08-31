package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSaveAndReadTodayBriefing(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	_, _, ok, err := s.TodayBriefing()
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected no briefing yet")
	}

	// TodayBriefing() keys off time.Now(), so the saved date must be the
	// actual current date, not a hardcoded literal (the plan's own snippet
	// hardcoded "2026-07-30", which was "today" only on the day the plan was
	// written -- that would silently fail to match once run on any other
	// date, since TodayBriefing() would be looking up a different string).
	today := time.Now().Format("2006-01-02")
	if err := s.SaveBriefing(today, "Quiet day: 2 tasks completed, no escalations."); err != nil {
		t.Fatal(err)
	}
	text, date, ok, err := s.TodayBriefing()
	if err != nil {
		t.Fatal(err)
	}
	if !ok || text != "Quiet day: 2 tasks completed, no escalations." {
		t.Fatalf("text=%q ok=%v", text, ok)
	}
	if date != today {
		t.Fatalf("date=%q, want %q -- callers (e.g. the dashboard) key dismissal off this exact string", date, today)
	}

	// Saving again for the same date must not error (idempotent, ticker
	// re-checks may race) and must not overwrite the first value.
	if err := s.SaveBriefing(today, "a second, different attempt"); err != nil {
		t.Fatal(err)
	}
	text2, _, _, err := s.TodayBriefing()
	if err != nil {
		t.Fatal(err)
	}
	if text2 != text {
		t.Fatalf("text changed on a second save: %q -> %q, want the first write to win", text, text2)
	}
}
