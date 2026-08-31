// internal/daemon/agent_steps_api_test.go
package daemon

import (
	"database/sql"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestSetAgentStepsEndpoint(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, err := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}

	body := `{"steps":["Read code","Write test","Implement"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agent/"+strconv.FormatInt(agentID, 10)+"/steps", strings.NewReader(body))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var stepsJSON string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT steps_json FROM agents WHERE id=?`, agentID).Scan(&stepsJSON)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stepsJSON, "Write test") {
		t.Fatalf("steps_json = %q, missing declared step", stepsJSON)
	}
}

func TestSetAgentStepsEndpointRejectsEmptySteps(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agent/"+strconv.FormatInt(agentID, 10)+"/steps", strings.NewReader(`{"steps":[]}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestSetAgentStepsEndpointRejectsUnknownAgent(t *testing.T) {
	d := newTestDaemon(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agent/9999/steps", strings.NewReader(`{"steps":["a"]}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestAdvanceAgentStepEndpoint(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err := d.store.SetAgentSteps(agentID, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agent/"+strconv.FormatInt(agentID, 10)+"/advance", strings.NewReader(`{"branch":"feature/x"}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var stepsDone int
	var branch string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT steps_done, COALESCE(branch,'') FROM agents WHERE id=?`, agentID).Scan(&stepsDone, &branch)
	}); err != nil {
		t.Fatal(err)
	}
	if stepsDone != 1 || branch != "feature/x" {
		t.Fatalf("steps_done=%d branch=%q, want 1/feature/x", stepsDone, branch)
	}
}

func TestAdvanceAgentStepEndpointRejectsUnknownAgent(t *testing.T) {
	d := newTestDaemon(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agent/9999/advance", strings.NewReader(`{}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestAdvanceAgentStepEndpointWithEmptyBodyOnExistingAgent(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err := d.store.SetAgentSteps(agentID, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agent/"+strconv.FormatInt(agentID, 10)+"/advance", strings.NewReader(""))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s, want 200", rec.Code, rec.Body.String())
	}

	var stepsDone int
	var branch string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT steps_done, COALESCE(branch,'') FROM agents WHERE id=?`, agentID).Scan(&stepsDone, &branch)
	}); err != nil {
		t.Fatal(err)
	}
	if stepsDone != 1 || branch != "" {
		t.Fatalf("steps_done=%d branch=%q, want 1 and empty branch", stepsDone, branch)
	}
}

func TestReportAgentActivityEndpoint(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/agent/"+strconv.FormatInt(agentID, 10)+"/activity", strings.NewReader(`{"summary":"validating the dashboard","branch":"feature/ui"}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var summary, branch, source string
	var at int64
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT last_activity, branch, activity_source, last_activity_at FROM agents WHERE id=?`, agentID).Scan(&summary, &branch, &source, &at)
	}); err != nil {
		t.Fatal(err)
	}
	if summary != "validating the dashboard" || branch != "feature/ui" || source != "reported" || at == 0 {
		t.Fatalf("activity = %q/%q/%q/%d", summary, branch, source, at)
	}
}
