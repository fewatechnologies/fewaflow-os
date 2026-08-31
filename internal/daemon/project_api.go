package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
)

// POST /api/project registers a workspace without creating a placeholder
// task. Normal session onboarding uses the same OnboardFromCwd path.
func (d *daemon) handleRegisterProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RootPath string `json:"root_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	root := strings.TrimSpace(req.RootPath)
	if root == "" {
		http.Error(w, "root_path required", http.StatusBadRequest)
		return
	}
	id, _, err := OnboardFromCwd(d.store, root)
	if err != nil {
		http.Error(w, "register project: "+err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"project_id": id})
}
