package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/llm"
)

// planLLM is indirected for testing, same pattern as elsewhere.
var planLLM = func(prompt string) (string, error) {
	return llm.Run(prompt, llm.RunOpts{Model: "haiku"})
}

type proposedCall struct {
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Body   map[string]any `json:"body"`
}

// isAllowedPlanCall enforces server-side the same endpoint allowlist the
// prompt asks the LLM to stick to. The frontend fetches whatever this
// handler returns with no validation of its own, so a hallucinating or
// malformed planner response must be filtered here, not merely discouraged
// in the prompt.
func isAllowedPlanCall(method, path string) bool {
	if method != "POST" {
		return false
	}
	if path == "/api/task" || path == "/api/question/answer" {
		return true
	}
	if strings.HasPrefix(path, "/api/agent/") && strings.HasSuffix(path, "/advance") {
		return true
	}
	return false
}

// handleCommandPlan turns a prose command into a PROPOSED list of concrete
// API calls -- it never executes them (the plan-confirm card: the owner
// reviews/edits/confirms client-side before anything runs). This is the one
// new backend surface in the whole plan; a full command ROUTER (one that
// also executes) is explicitly out of scope for now.
func (d *daemon) handleCommandPlan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prose string `json:"prose"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Prose == "" {
		http.Error(w, "prose required", http.StatusBadRequest)
		return
	}

	prompt := fmt.Sprintf(
		`The user typed this command into a dev-ops dashboard: %q

Reply with ONLY a JSON object {"calls":[{"method":"POST","path":"/api/task","body":{...}}, ...]}
using ONLY these known endpoints: POST /api/task {project_id?,title}, POST /api/agent/{id}/advance {branch?}, POST /api/question/answer {id,answer}.
If the command doesn't clearly map to one or more of these, reply {"calls":[]}.`,
		req.Prose)

	raw, err := planLLM(prompt)
	if err != nil {
		http.Error(w, "planning failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var resp struct {
		Calls []proposedCall `json:"calls"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		http.Error(w, "planner returned invalid JSON", http.StatusInternalServerError)
		return
	}

	allowed := resp.Calls[:0]
	for _, c := range resp.Calls {
		if isAllowedPlanCall(c.Method, c.Path) {
			allowed = append(allowed, c)
		}
	}
	resp.Calls = allowed

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
