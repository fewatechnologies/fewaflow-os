// internal/daemon/agent_register_api_test.go
package daemon

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestRegisterAgentEndpoint(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl work", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}

	body := `{"task_id":` + strconv.FormatInt(taskID, 10) + `,"sid":"sid-1","name":"implementer-1","role":"implementer"}`
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/agent/register", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ID == 0 {
		t.Fatal("expected a non-zero agent id")
	}
}

func TestRegisterAgentEndpointStoresProviderAndModel(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "provider-neutral work", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}

	body := `{"task_id":` + strconv.FormatInt(taskID, 10) + `,"sid":"codex-1","name":"codex-implementer","role":"implementer","provider":"Codex","model":"gpt-5.6"}`
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/agent/register", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var provider, model, source string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT provider, model, activity_source FROM agents WHERE sid='codex-1'`).Scan(&provider, &model, &source)
	}); err != nil {
		t.Fatal(err)
	}
	if provider != "codex" || model != "gpt-5.6" || source != "reported" {
		t.Fatalf("provider/model/source = %q/%q/%q", provider, model, source)
	}
}

func TestRegisterAgentRejectsMissingFields(t *testing.T) {
	d := newTestDaemon(t)
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/agent/register", strings.NewReader(`{"task_id":1}`)))
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
