package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// limitsRefresh is how often the daemon re-queries Claude Code's usage limits.
// One small authenticated GET per minute is negligible load and keeps the tile
// within a minute of what the `/usage` command would show.
const limitsRefresh = 60 * time.Second

// usageEndpoint is where Claude Code's own `/usage` reads the session (5h) and
// weekly (7d) limit utilisation. It is authenticated with the SAME OAuth token
// Claude Code stores in ~/.claude/.credentials.json, and requires the oauth beta
// header. These percentages are NEVER written to disk, so this live call is the
// only honest source of a "limit" — everything else on disk is usage *volume*.
const (
	usageEndpoint   = "https://api.anthropic.com/api/oauth/usage"
	oauthBetaHeader = "oauth-2025-04-20"
)

// LimitSnapshot is what the dashboard renders. When OK is false the tile shows
// "—" rather than a stale or fabricated number: correctness over a pretty tile
// (spec §9.4 — the board must not lie). Percents are utilisation (how much of
// the window is CONSUMED), matching what `/usage` shows. Resets are absolute
// unix-ms so the client formats a countdown directly.
type LimitSnapshot struct {
	OK              bool     `json:"ok"`
	Session         *float64 `json:"session_pct"`
	SessionResets   int64    `json:"session_resets"`
	SessionSeverity string   `json:"session_severity"`
	Weekly          *float64 `json:"weekly_pct"`
	WeeklyResets    int64    `json:"weekly_resets"`
	WeeklySeverity  string   `json:"weekly_severity"`
	FetchedAt       int64    `json:"fetched_at"`
	Reason          string   `json:"reason,omitempty"` // why OK is false
}

// usageResponse is the subset of /api/oauth/usage we parse. Both windows appear
// twice in the payload: as top-level objects (five_hour/seven_day, carrying the
// canonical utilisation + reset) and again inside limits[] (carrying the
// server's own severity classification). We take the NUMBERS from the former and
// the COLOUR from the latter, so the tile is coloured by Anthropic's own
// thresholds, never ones we invented.
type usageResponse struct {
	FiveHour usageWindow  `json:"five_hour"`
	SevenDay usageWindow  `json:"seven_day"`
	Limits   []usageLimit `json:"limits"`
}

type usageWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
}

type usageLimit struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
}

// limits polls the usage endpoint on a timer and caches the last snapshot. fetch
// is injectable so tests exercise buildSnapshot/refresh without a network.
type limits struct {
	mu    sync.RWMutex
	snap  LimitSnapshot
	fetch func() (usageResponse, error)
}

func newLimits() *limits { return &limits{} }

// start does one immediate refresh (so the tile is populated seconds after boot,
// not a minute later) then re-polls on the ticker until stop closes.
func (l *limits) start(stop <-chan struct{}) {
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

func (l *limits) snapshot() LimitSnapshot {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.snap
}

// refresh fetches once and replaces the snapshot. A failed call yields an
// honest degraded snapshot (OK=false, no numbers) rather than keeping a stale
// percentage the owner would read as current.
func (l *limits) refresh() {
	fetch := l.fetch
	if fetch == nil {
		fetch = fetchUsage
	}
	now := time.Now().UnixMilli()
	resp, err := fetch()
	if err != nil {
		l.mu.Lock()
		l.snap = LimitSnapshot{OK: false, FetchedAt: now, Reason: err.Error()}
		l.mu.Unlock()
		return
	}
	snap := buildSnapshot(resp, now)
	l.mu.Lock()
	l.snap = snap
	l.mu.Unlock()
}

// buildSnapshot is the pure mapping from API payload to tile snapshot, split
// from I/O so it is unit-tested without a network.
func buildSnapshot(resp usageResponse, now int64) LimitSnapshot {
	snap := LimitSnapshot{
		OK:            true,
		FetchedAt:     now,
		Session:       resp.FiveHour.Utilization,
		SessionResets: parseResetMs(resp.FiveHour.ResetsAt),
		Weekly:        resp.SevenDay.Utilization,
		WeeklyResets:  parseResetMs(resp.SevenDay.ResetsAt),
	}
	for _, lim := range resp.Limits {
		switch lim.Kind {
		case "session":
			snap.SessionSeverity = lim.Severity
		case "weekly_all":
			snap.WeeklySeverity = lim.Severity
		}
	}
	return snap
}

func parseResetMs(s string) int64 {
	if s == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// fetchUsage performs the real authenticated GET. It reads the OAuth access
// token FRESH from the credentials file on every call, so when Claude Code
// refreshes the token (rewriting the file) the daemon picks up the new one on
// the next poll with no restart.
func fetchUsage() (usageResponse, error) {
	token, err := readOAuthToken()
	if err != nil {
		return usageResponse{}, err
	}
	req, err := http.NewRequest(http.MethodGet, usageEndpoint, nil)
	if err != nil {
		return usageResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", oauthBetaHeader)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("User-Agent", "fewaflow")

	client := &http.Client{Timeout: 15 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return usageResponse{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return usageResponse{}, fmt.Errorf("usage endpoint: HTTP %d", res.StatusCode)
	}
	var out usageResponse
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return usageResponse{}, err
	}
	return out, nil
}

func credentialsPath() string {
	return filepath.Join(os.Getenv("HOME"), ".claude", ".credentials.json")
}

// readOAuthToken extracts claudeAiOauth.accessToken. It refuses an expired token
// (expiresAt in the past) up front, so the tile shows "oauth token expired"
// instead of firing a doomed 401 against Anthropic every minute.
func readOAuthToken() (string, error) {
	b, err := os.ReadFile(credentialsPath())
	if err != nil {
		return "", err
	}
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(b, &creds); err != nil {
		return "", err
	}
	tok := creds.ClaudeAiOauth.AccessToken
	if tok == "" {
		return "", errors.New("no claudeAiOauth.accessToken in credentials")
	}
	if exp := creds.ClaudeAiOauth.ExpiresAt; exp > 0 && exp < time.Now().UnixMilli() {
		return "", errors.New("oauth token expired")
	}
	return tok, nil
}
