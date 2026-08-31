package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// The real /api/oauth/usage body (trimmed to the fields we parse), so the test
// breaks if the contract we depend on changes shape.
const usageFixture = `{
  "five_hour": {"utilization": 22.0, "resets_at": "2026-07-22T11:59:59.954951+00:00"},
  "seven_day": {"utilization": 73.0, "resets_at": "2026-07-23T06:59:59.954974+00:00"},
  "limits": [
    {"kind": "session",   "severity": "normal"},
    {"kind": "weekly_all", "severity": "warning"},
    {"kind": "weekly_scoped", "severity": "normal"}
  ]
}`

func TestBuildSnapshotMapsWindowsAndSeverity(t *testing.T) {
	var resp usageResponse
	if err := json.Unmarshal([]byte(usageFixture), &resp); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	snap := buildSnapshot(resp, 12345)

	if !snap.OK {
		t.Fatal("snapshot should be OK")
	}
	if snap.FetchedAt != 12345 {
		t.Errorf("FetchedAt = %d, want 12345", snap.FetchedAt)
	}
	if snap.Session == nil || *snap.Session != 22 {
		t.Errorf("Session = %v, want 22", snap.Session)
	}
	if snap.Weekly == nil || *snap.Weekly != 73 {
		t.Errorf("Weekly = %v, want 73", snap.Weekly)
	}
	// severity comes from limits[] by kind, NOT from the top-level window objects.
	if snap.SessionSeverity != "normal" {
		t.Errorf("SessionSeverity = %q, want normal", snap.SessionSeverity)
	}
	if snap.WeeklySeverity != "warning" {
		t.Errorf("WeeklySeverity = %q, want warning", snap.WeeklySeverity)
	}
	// resets_at parses to a positive unix-ms.
	if snap.SessionResets <= 0 || snap.WeeklyResets <= 0 {
		t.Errorf("resets not parsed: session=%d weekly=%d", snap.SessionResets, snap.WeeklyResets)
	}
	if snap.WeeklyResets <= snap.SessionResets {
		t.Errorf("weekly reset (%d) should be later than session reset (%d)", snap.WeeklyResets, snap.SessionResets)
	}
}

func TestBuildSnapshotToleratesMissingUtilization(t *testing.T) {
	// A window with no utilization must yield a nil pointer (rendered as "—"),
	// never a fabricated 0%.
	snap := buildSnapshot(usageResponse{}, 1)
	if !snap.OK {
		t.Fatal("empty-but-valid payload is still OK")
	}
	if snap.Session != nil || snap.Weekly != nil {
		t.Errorf("missing utilization must stay nil, got session=%v weekly=%v", snap.Session, snap.Weekly)
	}
	if snap.SessionResets != 0 || snap.WeeklyResets != 0 {
		t.Errorf("missing resets_at must be 0, got %d/%d", snap.SessionResets, snap.WeeklyResets)
	}
}

func TestRefreshSuccessStoresSnapshot(t *testing.T) {
	pct := 50.0
	l := newLimits()
	l.fetch = func() (usageResponse, error) {
		return usageResponse{FiveHour: usageWindow{Utilization: &pct}}, nil
	}
	l.refresh()
	s := l.snapshot()
	if !s.OK || s.Session == nil || *s.Session != 50 {
		t.Fatalf("refresh did not store snapshot: %+v", s)
	}
}

func TestRefreshDegradesOnFetchError(t *testing.T) {
	l := newLimits()
	l.fetch = func() (usageResponse, error) { return usageResponse{}, errors.New("boom") }
	l.refresh()
	s := l.snapshot()
	if s.OK {
		t.Fatal("a failed fetch must produce an honest OK=false snapshot")
	}
	if s.Reason != "boom" {
		t.Errorf("Reason = %q, want boom", s.Reason)
	}
	if s.Session != nil || s.Weekly != nil {
		t.Error("degraded snapshot must carry no percentages (no stale numbers)")
	}
}

func TestReadOAuthToken(t *testing.T) {
	writeCreds := func(t *testing.T, body string) {
		t.Helper()
		home := t.TempDir()
		t.Setenv("HOME", home)
		dir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("valid", func(t *testing.T) {
		future := time.Now().Add(time.Hour).UnixMilli()
		writeCreds(t, `{"claudeAiOauth":{"accessToken":"tok-123","expiresAt":`+strconv.FormatInt(future, 10)+`}}`)
		tok, err := readOAuthToken()
		if err != nil || tok != "tok-123" {
			t.Fatalf("got (%q, %v), want (tok-123, nil)", tok, err)
		}
	})

	t.Run("expired", func(t *testing.T) {
		past := time.Now().Add(-time.Hour).UnixMilli()
		writeCreds(t, `{"claudeAiOauth":{"accessToken":"tok-123","expiresAt":`+strconv.FormatInt(past, 10)+`}}`)
		if _, err := readOAuthToken(); err == nil {
			t.Fatal("expired token must return an error, not fire a doomed 401")
		}
	})

	t.Run("missing token", func(t *testing.T) {
		writeCreds(t, `{"claudeAiOauth":{"accessToken":""}}`)
		if _, err := readOAuthToken(); err == nil {
			t.Fatal("empty accessToken must return an error")
		}
	})

	t.Run("no file", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if _, err := readOAuthToken(); err == nil {
			t.Fatal("missing credentials file must return an error")
		}
	})
}
