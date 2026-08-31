// internal/daemon/auto_review_test.go
package daemon

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestAutoReviewEndpointRejectsUnconfiguredProject(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	setTaskStatus(t, d.store, taskID, "in_review")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/auto-review", nil)
	d.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (no project_review_config row)", rec.Code)
	}
}

func TestAutoReviewBrowserCheckPassesOnReachableTarget(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer ts.Close()

	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	setTaskStatus(t, d.store, taskID, "in_review")
	err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO project_review_config(project_id,check_type,local_target) VALUES(1,'browser',?)`, ts.URL)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/auto-review", nil)
	d.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// the job runs in a goroutine; poll briefly for the verdict to land
	deadline := time.Now().Add(2 * time.Second)
	var status string
	for time.Now().Before(deadline) {
		if err := d.store.Read(func(db *sql.DB) error {
			return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
		}); err != nil {
			t.Fatal(err)
		}
		if status == "done" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status != "done" {
		t.Fatalf("status = %q after waiting, want done (auto-review should have passed a 200 target)", status)
	}
}
