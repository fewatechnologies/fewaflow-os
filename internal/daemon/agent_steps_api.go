package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// POST /api/agent/{id}/steps — an agent declares (or redeclares) its own
// step plan, right after registering. {id} is the FewaFlow-issued id
// returned by POST /api/agent/register — NOT any Claude-internal
// transcript identifier (no such linkage exists or is needed; see the
// design doc).
func (d *daemon) handleSetAgentSteps(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad agent id", http.StatusBadRequest)
		return
	}
	var req struct {
		Steps []string `json:"steps"`
	}
	if jerr := json.NewDecoder(r.Body).Decode(&req); jerr != nil || len(req.Steps) == 0 {
		http.Error(w, "steps required", http.StatusBadRequest)
		return
	}
	if err := d.store.SetAgentSteps(id, req.Steps); err != nil {
		if errors.Is(err, store.ErrAgentNotFound) {
			http.Error(w, "agent not found", http.StatusNotFound)
			return
		}
		log.Printf("api/agent/%d/steps: %v", id, err)
		http.Error(w, "set steps failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// POST /api/agent/{id}/advance — mark the next declared step done,
// optionally reporting the agent's current branch in the same call (a
// natural checkpoint — finishing a step is already the moment an agent
// would check in).
func (d *daemon) handleAdvanceAgentStep(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad agent id", http.StatusBadRequest)
		return
	}
	var req struct {
		Branch string `json:"branch"`
	}
	if jerr := json.NewDecoder(r.Body).Decode(&req); jerr != nil && jerr != io.EOF {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := d.store.AdvanceAgentStep(id, req.Branch); err != nil {
		if errors.Is(err, store.ErrAgentNotFound) {
			http.Error(w, "agent not found", http.StatusNotFound)
			return
		}
		log.Printf("api/agent/%d/advance: %v", id, err)
		http.Error(w, "advance failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// POST /api/agent/{id}/activity is a provider-neutral checkpoint. Any runner
// can use it to keep the owner informed without exposing a private transcript
// or depending on Claude/Codex-specific hooks. {summary, branch?}.
func (d *daemon) handleReportAgentActivity(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad agent id", http.StatusBadRequest)
		return
	}
	var req struct {
		Summary string `json:"summary"`
		Branch  string `json:"branch"`
	}
	if jerr := json.NewDecoder(r.Body).Decode(&req); jerr != nil && jerr != io.EOF {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if len(req.Summary) > 280 || len(req.Branch) > 255 {
		http.Error(w, "summary or branch too long", http.StatusBadRequest)
		return
	}
	if err := d.store.ReportAgentActivity(id, req.Summary, req.Branch); err != nil {
		if errors.Is(err, store.ErrAgentNotFound) {
			http.Error(w, "agent not found", http.StatusNotFound)
			return
		}
		log.Printf("api/agent/%d/activity: %v", id, err)
		http.Error(w, "activity update failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}
