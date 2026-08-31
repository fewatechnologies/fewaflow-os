package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardDisablesBrowserCaching(t *testing.T) {
	d := newTestDaemon(t)
	rec := httptest.NewRecorder()
	d.handleDashboard(rec, httptest.NewRequest("GET", "/", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestDashboardServesEmbeddedStreakAssets(t *testing.T) {
	d := newTestDaemon(t)
	for _, path := range []string{"/assets/fire_streak.png", "/assets/ice_streak.png"} {
		rec := httptest.NewRecorder()
		d.handleDashboard(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.Len() == 0 {
			t.Fatalf("GET %s: status=%d type=%q bytes=%d", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
	}
}

func TestDashboardUsesRoomierResponsiveOverviewLayout(t *testing.T) {
	html := string(dashboardHTML)
	for _, marker := range []string{
		".top{flex:0 0 auto;display:flex;align-items:stretch;height:50px",
		"min-height:118px",
		"@media (max-width:1440px)",
		"@media (max-width:1180px)",
		"weekKey===todayKey?'starts today':'Mon–today'",
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("dashboard is missing responsive overview marker %q", marker)
		}
	}
}

func TestDashboardKeepsOverviewMinimalAndArchivesCompletedWork(t *testing.T) {
	html := string(dashboardHTML)
	for _, marker := range []string{
		"Hidden projects",
		"side-project-select",
		"data-hide-project",
		"workspace-lane",
		"mission-board",
		"Task archive",
		"Awaiting your reply",
		"Active workers",
		"side-brand",
		"Interventions",
		"Recent supervision",
		"Ask Jarvis",
		"scrim.onclick=e=>{ if(e.target===scrim) closeCmdBar(); }",
		"Daily activity · last 366 days",
		"localDayKey",
		"activity_daily",
		"commit_daily",
		"activity_windows",
		"activity_streak",
		"function streakWidget()",
		"Streak frozen",
		"function activitySummary()",
		"This month",
		"API estimate",
		"Work is being done now.",
		"The work is ready for you to check.",
		"Request changes",
		"Questions waiting for your reply",
		"task-detail-title",
		"taskDetailPanel",
		"Task details",
		"providerLimitTile",
		"Codex / ChatGPT",
		"codex_limits",
		"current not reported",
		"session ·5h",
		"weekly ·7d",
		"function openQuestions(pid=selectedProjectID())",
		"function openDashboardPopup(kind)",
		"Archive from board",
		"Restore to backlog",
		"AI response",
		"Clear from Done",
		"View cleared tasks",
		"data-clear-done-task",
		"unpriced_tok",
		"API-equiv estimate",
		"price unavailable",
		"Working models",
		"usage_by_model_period",
		"Last 24h %",
		"reasoning_effort_by_session",
		"Reasoning effort",
		"function renderModels()",
		"Waiting for terminal",
		"function taskStatusLabel(t)",
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("dashboard is missing owner-workflow marker %q", marker)
		}
	}
	for _, removed := range []string{"qdeck", "live / blocked / awaiting you", "spend by model", "modelUsageTile", "Needs your attention", "Current work", "Active coding chats"} {
		if strings.Contains(html, removed) {
			t.Fatalf("dashboard still includes removed clutter %q", removed)
		}
	}
}
