package daemon

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestArchiveAndRestoreBacklogTask(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	projectID := int64(1)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: projectID, Title: "old task", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}

	archive := httptest.NewRecorder()
	d.mux.ServeHTTP(archive, httptest.NewRequest(http.MethodPost, "/api/task/"+strconv.FormatInt(taskID, 10)+"/archive", nil))
	if archive.Code != http.StatusOK {
		t.Fatalf("archive status=%d body=%s", archive.Code, archive.Body.String())
	}
	assertTaskStatus(t, d.store, taskID, "archived")

	restore := httptest.NewRecorder()
	d.mux.ServeHTTP(restore, httptest.NewRequest(http.MethodPost, "/api/task/"+strconv.FormatInt(taskID, 10)+"/restore", nil))
	if restore.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", restore.Code, restore.Body.String())
	}
	assertTaskStatus(t, d.store, taskID, "unclaimed")

	again := httptest.NewRecorder()
	d.mux.ServeHTTP(again, httptest.NewRequest(http.MethodPost, "/api/task/"+strconv.FormatInt(taskID, 10)+"/restore", nil))
	if again.Code != http.StatusBadRequest {
		t.Fatalf("second restore status=%d body=%s", again.Code, again.Body.String())
	}
}

func TestArchiveRejectsStartedTask(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	projectID := int64(1)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: projectID, Title: "working task", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/task/"+strconv.FormatInt(taskID, 10)+"/archive", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("archive status=%d body=%s", rec.Code, rec.Body.String())
	}
	assertTaskStatus(t, d.store, taskID, "in_progress")
}

func TestClearDoneTaskEndpoint(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, err := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "finished", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='done' WHERE id=?`, taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/task/"+strconv.FormatInt(taskID, 10)+"/clear", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", rec.Code, rec.Body.String())
	}
	assertTaskStatus(t, d.store, taskID, "cleared")

	rec = httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/task/"+strconv.FormatInt(taskID, 10)+"/clear", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("second clear status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/task/"+strconv.FormatInt(taskID, 10)+"/restore", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("restore cleared status=%d body=%s", rec.Code, rec.Body.String())
	}
	assertTaskStatus(t, d.store, taskID, "done")
}

func assertTaskStatus(t *testing.T, s *store.Store, taskID int64, want string) {
	t.Helper()
	var got string
	if err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&got)
	}); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("task status=%q want %q", got, want)
	}
}
