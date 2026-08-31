package daemon

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// POST /api/task creates a task. Body: {project_id?, root_path?, title}. The
// gear and risk tier are precomputed HERE at creation time (a deterministic
// lookup, never an LLM turn) — a `[gear:N]` tag in the title overrides.
func (d *daemon) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID int64  `json:"project_id"`
		RootPath  string `json:"root_path"`
		Title     string `json:"title"`
		Source    string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		http.Error(w, "title required", http.StatusBadRequest)
		return
	}
	projectID := req.ProjectID
	if projectID == 0 && req.RootPath != "" {
		id, _, err := OnboardFromCwd(d.store, req.RootPath)
		if err != nil {
			log.Printf("api/task: onboard %s: %v", req.RootPath, err)
			http.Error(w, "cannot resolve project", http.StatusBadRequest)
			return
		}
		projectID = id
	}
	if projectID == 0 {
		http.Error(w, "project_id or root_path required", http.StatusBadRequest)
		return
	}

	clean, override := store.ParseGearOverride(title)
	gear, risk := store.SuggestGearRisk(clean)
	if override != 0 {
		gear = override
	}
	source := req.Source
	if source == "" {
		source = "dashboard"
	}
	id, err := d.store.CreateTask(store.NewTask{
		ProjectID: projectID, Title: clean, Gear: gear, RiskTier: risk, Source: source,
	})
	if err != nil {
		log.Printf("api/task: create: %v", err)
		http.Error(w, "create failed", http.StatusInternalServerError)
		return
	}
	d.writer.Enqueue(Event{Kind: "task.created", Text: clean})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "gear": gear, "risk": risk, "title": clean})
}
