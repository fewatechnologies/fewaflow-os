package daemon

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestAPIStateExposesLifecycleFields(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	setTaskStatus(t, d.store, taskID, "in_review")
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET tests_passed=1, body='' WHERE id=?`, taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.RegisterAgent(taskID, "sid-1", "implementer-1", "implementer"); err != nil {
		t.Fatal(err)
	}
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO project_review_config(project_id,check_type,local_target) VALUES(1,'browser','http://local')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if _, ok := state["codex_limits"].(map[string]any); !ok {
		t.Fatalf("codex_limits missing or wrong type: %#v", state["codex_limits"])
	}
	if windows, ok := state["activity_windows"].(map[string]any); !ok || windows["today"] == "" || windows["week_start"] == "" || windows["month_start"] == "" {
		t.Fatalf("activity_windows missing or incomplete: %#v", state["activity_windows"])
	}
	if streak, ok := state["activity_streak"].(map[string]any); !ok || streak["state"] == "" {
		t.Fatalf("activity_streak missing or incomplete: %#v", state["activity_streak"])
	}

	tasks := state["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(tasks))
	}
	taskMap := tasks[0].(map[string]any)
	if taskMap["tests_passed"] != true {
		t.Fatalf("tests_passed = %v, want true", taskMap["tests_passed"])
	}

	agents := state["agents"].([]any)
	if len(agents) != 1 || agents[0].(map[string]any)["name"] != "implementer-1" {
		t.Fatalf("agents = %+v", agents)
	}

	cfgs, ok := state["project_review_config"].([]any)
	if !ok || len(cfgs) != 1 {
		t.Fatalf("project_review_config = %+v", state["project_review_config"])
	}
	cfg := cfgs[0].(map[string]any)
	if cfg["check_type"] != "browser" || cfg["local_target"] != "http://local" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestAPIStateActivityCalendarIncludesProviderNeutralWork(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state)
			VALUES('codex-calendar','codex','b',0,0,1,'h',1,'live')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,source,owner_sid) VALUES(1,'Codex work','in_progress','chat:codex-calendar','codex-calendar')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	days, ok := state["activity_daily"].([]any)
	if !ok || len(days) == 0 {
		t.Fatalf("activity_daily = %#v, want tracked Codex activity", state["activity_daily"])
	}
	if days[len(days)-1].(map[string]any)["count"].(float64) < 2 {
		t.Fatalf("activity_daily = %#v, want session and task actions", days)
	}
}

func TestAPIStateExposesDailyCommits(t *testing.T) {
	d := newTestDaemon(t)
	d.tel.SetCommitDaily(map[string]int{"2026-08-30": 3})

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	days, ok := state["commit_daily"].([]any)
	if !ok || len(days) != 1 {
		t.Fatalf("commit_daily = %#v", state["commit_daily"])
	}
	day := days[0].(map[string]any)
	if day["d"] != "2026-08-30" || day["count"] != float64(3) {
		t.Fatalf("commit_daily day = %#v", day)
	}
}

func TestAPIStateExposesAgentSteps(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	agentID, err := d.store.RegisterAgent(taskID, "sid-1", "implementer-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.SetAgentSteps(agentID, []string{"Read code", "Write test", "Implement"}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AdvanceAgentStep(agentID, "feature/x"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}

	agents := state["agents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("agents = %d, want 1", len(agents))
	}
	a := agents[0].(map[string]any)
	steps, ok := a["steps"].([]any)
	if !ok || len(steps) != 3 || steps[1] != "Write test" {
		t.Fatalf("steps = %+v", a["steps"])
	}
	if a["steps_done"] != float64(1) {
		t.Fatalf("steps_done = %v, want 1", a["steps_done"])
	}
	if a["branch"] != "feature/x" {
		t.Fatalf("branch = %v, want feature/x", a["branch"])
	}
}

func TestAPIStateExposesProviderNeutralAgentActivity(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "provider-neutral work", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	agentID, err := d.store.RegisterAgentWithMetadata(store.AgentRegistration{
		TaskID: taskID, SID: "codex-run-1", Name: "codex-implementer", Role: "implementer", Provider: "codex", Model: "gpt-5.6",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.ReportAgentActivity(agentID, "checking responsive layout", "feature/ui"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	agent := state["agents"].([]any)[0].(map[string]any)
	if agent["provider"] != "codex" || agent["model"] != "gpt-5.6" || agent["activity_source"] != "reported" {
		t.Fatalf("identity = %+v", agent)
	}
	if agent["last_activity"] != "checking responsive layout" || agent["last_activity_at"] == nil {
		t.Fatalf("activity = %+v", agent)
	}
}

func TestAPIStateExposesLiveCodexSessionWithoutAgent(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state,seen_at,cwd,branch)
			VALUES('codex-chat-1','codex','boot',42,1,42,'host',1,'live',unixepoch(),'/repo','feature/live-chat')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	sessions := state["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("sessions = %+v", sessions)
	}
	session := sessions[0].(map[string]any)
	if session["provider"] != "codex" || session["state"] != "live" || session["branch"] != "feature/live-chat" {
		t.Fatalf("session = %+v", session)
	}
}

func TestAPIStateExposesMasterBreakerDefault(t *testing.T) {
	d := newTestDaemon(t)

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}

	mb, ok := state["master_breaker"].(map[string]any)
	if !ok {
		t.Fatalf("master_breaker = %+v, want an object", state["master_breaker"])
	}
	if mb["tripped"] != false {
		t.Fatalf("tripped = %v, want false", mb["tripped"])
	}
	if mb["trip_count"] != float64(0) {
		t.Fatalf("trip_count = %v, want 0", mb["trip_count"])
	}
	if _, present := mb["window_start"]; present {
		t.Fatalf("window_start = %v, want absent while NULL", mb["window_start"])
	}
	if _, present := mb["tripped_at"]; present {
		t.Fatalf("tripped_at = %v, want absent while NULL", mb["tripped_at"])
	}
}

func TestAPIStateExposesMasterBreakerAfterTrip(t *testing.T) {
	d := newTestDaemon(t)

	for i := 0; i < store.MasterBreakerTripThreshold; i++ {
		if _, err := d.store.BumpMasterBreaker("error"); err != nil {
			t.Fatal(err)
		}
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}

	mb, ok := state["master_breaker"].(map[string]any)
	if !ok {
		t.Fatalf("master_breaker = %+v, want an object", state["master_breaker"])
	}
	if mb["tripped"] != true {
		t.Fatalf("tripped = %v, want true", mb["tripped"])
	}
	if mb["trip_count"] != float64(store.MasterBreakerTripThreshold) {
		t.Fatalf("trip_count = %v, want %d", mb["trip_count"], store.MasterBreakerTripThreshold)
	}
	if _, present := mb["tripped_at"]; !present {
		t.Fatal("tripped_at absent, want present once tripped")
	}
	if _, present := mb["window_start"]; !present {
		t.Fatal("window_start absent, want present once a bump has landed")
	}

	// Reset and confirm the state poll reflects it -- the Supervisor tab's
	// only write path (POST /api/master/reset, already live from Task 3).
	resetReq := httptest.NewRequest("POST", "/api/master/reset", nil)
	resetRec := httptest.NewRecorder()
	d.mux.ServeHTTP(resetRec, resetReq)
	if resetRec.Code != http.StatusNoContent {
		t.Fatalf("reset status = %d", resetRec.Code)
	}

	rec2 := httptest.NewRecorder()
	d.mux.ServeHTTP(rec2, httptest.NewRequest("GET", "/api/state", nil))
	var state2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &state2); err != nil {
		t.Fatal(err)
	}
	mb2 := state2["master_breaker"].(map[string]any)
	if mb2["tripped"] != false {
		t.Fatalf("tripped after reset = %v, want false", mb2["tripped"])
	}
}

func TestHandleCommandPlanReturnsProposedCalls(t *testing.T) {
	d := newTestDaemon(t)

	orig := planLLM
	planLLM = func(prompt string) (string, error) {
		return `{"calls":[{"method":"POST","path":"/api/task","body":{"title":"fix pricing bug"}}]}`, nil
	}
	defer func() { planLLM = orig }()

	req := httptest.NewRequest("POST", "/api/command/plan", strings.NewReader(`{"prose":"file a bug for the pricing issue"}`))
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Calls []struct {
			Method string         `json:"method"`
			Path   string         `json:"path"`
			Body   map[string]any `json:"body"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Calls) != 1 || resp.Calls[0].Path != "/api/task" {
		t.Fatalf("calls=%+v", resp.Calls)
	}
}

func TestHandleCommandPlanRejectsMalformedPlannerOutput(t *testing.T) {
	d := newTestDaemon(t)

	orig := planLLM
	planLLM = func(prompt string) (string, error) {
		return `not json at all`, nil
	}
	defer func() { planLLM = orig }()

	req := httptest.NewRequest("POST", "/api/command/plan", strings.NewReader(`{"prose":"do something"}`))
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, req)

	if w.Code == http.StatusOK {
		t.Fatalf("expected a non-200 status for malformed planner output, got 200: %s", w.Body.String())
	}
}
