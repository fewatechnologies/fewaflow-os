package daemon

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestHandleMasterReviewDrivesTaskToDone(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "fix off-by-one", Gear: 1, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	err = d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_review', tests_passed=1 WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("POST", fmt.Sprintf("/api/task/%d/master-review", taskID), nil)
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	// handleMasterReview runs the check synchronously (unlike
	// auto_review.go's goroutine pattern) -- master.Review's LLM call is
	// bounded the same way every other internal/llm caller's is, so a
	// synchronous call keeps this test deterministic without a sleep/poll.
	var status string
	err = d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "done" {
		t.Fatalf("status=%q, want done", status)
	}
}

func TestHandleMasterReviewRejectsBadTaskID(t *testing.T) {
	d := newTestDaemon(t)

	req := httptest.NewRequest("POST", "/api/task/notanumber/master-review", nil)
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", w.Code, w.Body.String())
	}
}

func TestHandleMasterReviewFailsWhenTaskNotInReview(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	// Task exists but is still 'unclaimed', not 'in_review' -- master.Review
	// should refuse (no tests_passed signal, no expected_output contract, per
	// its own already-tested fallback-to-manual-review error path).
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "not ready yet", Gear: 1, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("POST", fmt.Sprintf("/api/task/%d/master-review", taskID), nil)
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s, want 500 (master.Review has nothing to decide on this task)", w.Code, w.Body.String())
	}
}
