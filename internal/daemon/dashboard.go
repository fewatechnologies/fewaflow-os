package daemon

import (
	_ "embed"
	"net/http"
)

// dashboardHTML is the Phase-1 status dashboard, served at / on nexus.local.
// It fetches /api/state and renders real projects, sessions and health. The
// full task board (the mockup) is Phase 2, wired once the inbox populates tasks.
//
//go:embed dashboard.html
var dashboardHTML []byte

//go:embed assets/fire_streak.png
var fireStreakPNG []byte

//go:embed assets/ice_streak.png
var iceStreakPNG []byte

func (d *daemon) handleDashboard(w http.ResponseWriter, r *http.Request) {
	var body []byte
	switch r.URL.Path {
	case "/":
		body = dashboardHTML
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
	case "/assets/fire_streak.png":
		body = fireStreakPNG
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
	case "/assets/ice_streak.png":
		body = iceStreakPNG
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
	default:
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(body)
}
