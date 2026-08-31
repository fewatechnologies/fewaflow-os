package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// CodexLimitSnapshot is the most recent capacity report Codex wrote to its
// local session stream. Unlike Claude's OAuth endpoint, Codex exposes this as
// part of normal token-count events, so no account token is read or sent by
// FewaFlow. A nil percentage means Codex did not report that window.
type CodexLimitSnapshot struct {
	OK                   bool     `json:"ok"`
	Current              *float64 `json:"current_pct"`
	CurrentWindowMinutes int64    `json:"current_window_minutes"`
	CurrentResets        int64    `json:"current_resets"`
	Weekly               *float64 `json:"weekly_pct"`
	WeeklyLast24         *float64 `json:"weekly_last_24h_pct"`
	WeeklyWindowMinutes  int64    `json:"weekly_window_minutes"`
	WeeklyResets         int64    `json:"weekly_resets"`
	Plan                 string   `json:"plan,omitempty"`
	ReportedAt           int64    `json:"reported_at"`
	FetchedAt            int64    `json:"fetched_at"`
	Reason               string   `json:"reason,omitempty"`
}

type codexLimits struct {
	mu   sync.RWMutex
	snap CodexLimitSnapshot
	dir  func() string
	now  func() time.Time
}

// Limit reports are emitted on each current Codex turn. There is no reason to
// reread years of archived rollouts for a live account window (telemetry owns
// that expensive historical scan); keeping this small avoids charging the
// daemon's cgroup page cache twice during startup.
const codexLimitReportMaxAge = 48 * time.Hour

func newCodexLimits() *codexLimits {
	return &codexLimits{dir: codexSessionsDir, now: time.Now}
}

func (l *codexLimits) start(stop <-chan struct{}) {
	l.refresh()
	t := time.NewTicker(limitsRefresh)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			l.refresh()
		}
	}
}

func (l *codexLimits) snapshot() CodexLimitSnapshot {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.snap
}

func (l *codexLimits) refresh() {
	now := l.now()
	report, ok := latestCodexLimitReport(l.dir())
	snap := CodexLimitSnapshot{FetchedAt: now.UnixMilli()}
	if !ok {
		snap.Reason = "no Codex limit report yet"
	} else {
		snap = codexSnapshot(report, now)
		if used, ok := codexWeeklyUsageLast24h(l.dir(), now); ok {
			snap.WeeklyLast24 = &used
		}
	}
	l.mu.Lock()
	l.snap = snap
	l.mu.Unlock()
}

type codexLimitWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes int64    `json:"window_minutes"`
	ResetsAt      int64    `json:"resets_at"`
}

type codexLimitReport struct {
	At        time.Time
	Primary   *codexLimitWindow
	Secondary *codexLimitWindow
	Plan      string
}

// codexSnapshot maps the provider's own limit windows by duration. Codex has
// shipped account shapes with either one weekly window or both a short and a
// weekly window; never derive a missing window from token volume.
func codexSnapshot(report codexLimitReport, now time.Time) CodexLimitSnapshot {
	snap := CodexLimitSnapshot{
		OK:         true,
		Plan:       report.Plan,
		ReportedAt: report.At.UnixMilli(),
		FetchedAt:  now.UnixMilli(),
	}
	for _, w := range []*codexLimitWindow{report.Primary, report.Secondary} {
		if w == nil || w.UsedPercent == nil || w.WindowMinutes <= 0 || *w.UsedPercent < 0 {
			continue
		}
		if isWeeklyCodexWindow(w.WindowMinutes) {
			// If more than one long window appears, prefer the one closest to a
			// seven-day period for the weekly dashboard cell.
			if snap.Weekly == nil || weeklyDistance(w.WindowMinutes) < weeklyDistance(snap.WeeklyWindowMinutes) {
				snap.Weekly = w.UsedPercent
				snap.WeeklyWindowMinutes = w.WindowMinutes
				snap.WeeklyResets = unixSecondsMillis(w.ResetsAt)
			}
			continue
		}
		// The shortest reported non-weekly period is the current window.
		if snap.Current == nil || w.WindowMinutes < snap.CurrentWindowMinutes {
			snap.Current = w.UsedPercent
			snap.CurrentWindowMinutes = w.WindowMinutes
			snap.CurrentResets = unixSecondsMillis(w.ResetsAt)
		}
	}
	if snap.Current == nil && snap.Weekly == nil {
		snap.OK = false
		snap.Reason = "Codex reported no limit windows"
	}
	return snap
}

func isWeeklyCodexWindow(minutes int64) bool { return minutes >= 6*24*60 }

func weeklyDistance(minutes int64) int64 {
	const week = int64(7 * 24 * 60)
	if minutes > week {
		return minutes - week
	}
	return week - minutes
}

// codexWeeklyUsageLast24h derives an account-limit delta only from Codex's
// own historical weekly percentage reports. Local token counts cannot answer
// this: cached/context tokens are not a subscription quota, and mixing them
// previously produced impossible percentages above 100.
func codexWeeklyUsageLast24h(root string, now time.Time) (float64, bool) {
	cutoff := now.Add(-24 * time.Hour)
	var before, latest codexLimitReport
	haveBefore, haveLatest := false, false
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().Before(now.Add(-8*24*time.Hour)) {
			return nil
		}
		scanCodexLimitFile(path, func(report codexLimitReport) {
			if report.At.After(now) {
				return
			}
			if report.At.Before(cutoff) || report.At.Equal(cutoff) {
				if !haveBefore || report.At.After(before.At) {
					before, haveBefore = report, true
				}
			}
			if !haveLatest || report.At.After(latest.At) {
				latest, haveLatest = report, true
			}
		})
		return nil
	})
	if !haveBefore || !haveLatest || !latest.At.After(before.At) {
		return 0, false
	}
	start, startOK := weeklyCodexWindow(before)
	end, endOK := weeklyCodexWindow(latest)
	if !startOK || !endOK || start.ResetsAt != end.ResetsAt {
		return 0, false // a reset occurred, so the two percentages are incomparable
	}
	delta := *end.UsedPercent - *start.UsedPercent
	if delta < 0 {
		return 0, false
	}
	return delta, true
}

func weeklyCodexWindow(report codexLimitReport) (*codexLimitWindow, bool) {
	var best *codexLimitWindow
	for _, w := range []*codexLimitWindow{report.Primary, report.Secondary} {
		if w == nil || w.UsedPercent == nil || w.WindowMinutes <= 0 || !isWeeklyCodexWindow(w.WindowMinutes) {
			continue
		}
		if best == nil || weeklyDistance(w.WindowMinutes) < weeklyDistance(best.WindowMinutes) {
			best = w
		}
	}
	return best, best != nil
}

func unixSecondsMillis(seconds int64) int64 {
	if seconds <= 0 {
		return 0
	}
	return seconds * 1000
}

func latestCodexLimitReport(root string) (codexLimitReport, bool) {
	var latest codexLimitReport
	found := false
	cutoff := time.Now().Add(-codexLimitReportMaxAge)
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !bytes.HasSuffix([]byte(path), []byte(".jsonl")) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().Before(cutoff) {
			return nil
		}
		scanCodexLimitFile(path, func(report codexLimitReport) {
			if !found || report.At.After(latest.At) {
				latest, found = report, true
			}
		})
		return nil
	})
	return latest, found
}

// scanCodexLimitFile shares telemetry's bounded-line discipline: large prompt
// and tool records are skipped, while the small token_count events are decoded.
func scanCodexLimitFile(path string, add func(codexLimitReport)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	const fragmentSize = 256 * 1024
	reader := bufio.NewReaderSize(f, fragmentSize)
	limitTag := []byte(`"rate_limits"`)
	oversizedLine := false
	for {
		fragment, readErr := reader.ReadSlice('\n')
		if !oversizedLine && readErr != bufio.ErrBufferFull && bytes.Contains(fragment, limitTag) {
			if report, ok := codexLimitReportLine(fragment); ok {
				add(report)
			}
		}
		if readErr == bufio.ErrBufferFull {
			oversizedLine = true
			continue
		}
		oversizedLine = false
		if readErr != nil {
			return
		}
	}
}

func codexLimitReportLine(line []byte) (codexLimitReport, bool) {
	var rec struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Type       string `json:"type"`
			RateLimits struct {
				Primary   *codexLimitWindow `json:"primary"`
				Secondary *codexLimitWindow `json:"secondary"`
				Plan      string            `json:"plan_type"`
			} `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "event_msg" || rec.Payload.Type != "token_count" {
		return codexLimitReport{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if err != nil || (rec.Payload.RateLimits.Primary == nil && rec.Payload.RateLimits.Secondary == nil) {
		return codexLimitReport{}, false
	}
	return codexLimitReport{At: at, Primary: rec.Payload.RateLimits.Primary, Secondary: rec.Payload.RateLimits.Secondary, Plan: rec.Payload.RateLimits.Plan}, true
}
