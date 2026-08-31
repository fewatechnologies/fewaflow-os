package daemon

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// POST /api/agent/register — a subagent's mandatory first call once it
// starts task-bound work. Not hard-enforced: the daemon never treats a
// provider transcript as the universal source of truth and never dispatches
// agents itself, so it cannot force this call — a subagent that skips it just
// shows up without a name on its card (same shadow-mode "log and surface,
// never silently block" pattern every other FewaFlow gate uses).
func (d *daemon) handleRegisterAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID   int64  `json:"task_id"`
		SID      string `json:"sid"`
		Name     string `json:"name"`
		Role     string `json:"role"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.TaskID == 0 || req.Name == "" || req.Role == "" {
		http.Error(w, "task_id, name, and role required", http.StatusBadRequest)
		return
	}
	req.Provider = strings.ToLower(strings.TrimSpace(req.Provider))
	req.Model = strings.TrimSpace(req.Model)
	if len(req.Provider) > 64 || len(req.Model) > 128 {
		http.Error(w, "provider or model too long", http.StatusBadRequest)
		return
	}
	id, err := d.store.RegisterAgentWithMetadata(store.AgentRegistration{
		TaskID: req.TaskID, SID: req.SID, Name: req.Name, Role: req.Role,
		Provider: req.Provider, Model: req.Model,
	})
	if err != nil {
		log.Printf("api/agent/register: %v", err)
		http.Error(w, "register failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
}
