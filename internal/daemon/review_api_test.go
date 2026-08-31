// internal/daemon/review_api_test.go
package daemon

import (
	"database/sql"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func setTaskStatus(t *testing.T, s *store.Store, taskID int64, status string) {
	t.Helper()
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status=? WHERE id=?`, status, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSubmitReviewEndpoint(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	setTaskStatus(t, d.store, taskID, "in_progress")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/submit-review", strings.NewReader(`{"tests_passed":true}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var status string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "in_review" {
		t.Fatalf("status = %q, want in_review", status)
	}
}

func TestSubmitReviewEndpointRejectsWrongState(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	// still 'unclaimed'

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/submit-review", strings.NewReader(`{"tests_passed":true}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestVerdictEndpointPass(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	setTaskStatus(t, d.store, taskID, "in_review")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/verdict", strings.NewReader(`{"result":"pass","reviewer":"owner"}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "done" {
		t.Fatalf("status = %q, want done", status)
	}
}

func TestVerdictEndpointFailRejectsBadResult(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	setTaskStatus(t, d.store, taskID, "in_review")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/verdict", strings.NewReader(`{"result":"maybe"}`))
	d.mux.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestOwnerFeedbackStartsCodexContinuation(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	cwd := t.TempDir()
	const sid = "11111111-1111-1111-1111-111111111111"
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE projects SET root_path=? WHERE id=1`, cwd); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state,cwd) VALUES(?,?,?,?,?,?,?,?,?,?)`, sid, "codex", "b", 0, 0, 1, "h", 1, "dead", cwd); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,source,owner_sid) VALUES(1,'impl','in_review','chat:'+?,?)`, sid, sid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT id FROM tasks WHERE owner_sid=?`, sid).Scan(&taskID)
	}); err != nil {
		t.Fatal(err)
	}
	original := feedbackCommand
	feedbackCommand = func(dir, gotSID, prompt string) *exec.Cmd {
		if dir != cwd || gotSID != sid || !strings.Contains(prompt, "Fix the footer") {
			t.Fatalf("continuation got dir=%q sid=%q prompt=%q", dir, gotSID, prompt)
		}
		return exec.Command("sh", "-c", "exit 0")
	}
	t.Cleanup(func() { feedbackCommand = original })

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/verdict", strings.NewReader(`{"result":"fail","reason":"Fix the footer","reviewer":"owner"}`)))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(time.Second)
	for {
		var status, runStatus, detail string
		err := d.store.Read(func(db *sql.DB) error {
			if err := db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
				return err
			}
			return db.QueryRow(`SELECT status,detail FROM feedback_runs WHERE task_id=?`, taskID).Scan(&runStatus, &detail)
		})
		if err != nil {
			t.Fatal(err)
		}
		if status == "in_progress" && runStatus == "completed" {
			if detail != "Codex continuation finished" {
				t.Fatalf("detail = %q", detail)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task=%q feedback=%q after timeout", status, runStatus)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOwnerFeedbackFailureReturnsTaskToRework(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	cwd := t.TempDir()
	const sid = "22222222-2222-2222-2222-222222222222"
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE projects SET root_path=? WHERE id=1`, cwd); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state,cwd) VALUES(?,?,?,?,?,?,?,?,?,?)`, sid, "codex", "b", 0, 0, 1, "h", 1, "dead", cwd); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,owner_sid) VALUES(1,'impl','in_review',?)`, sid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT id FROM tasks WHERE owner_sid=?`, sid).Scan(&taskID)
	}); err != nil {
		t.Fatal(err)
	}
	original := feedbackCommand
	feedbackCommand = func(_, _, _ string) *exec.Cmd {
		return exec.Command("sh", "-c", "echo 'resume session unavailable' >&2; exit 1")
	}
	t.Cleanup(func() { feedbackCommand = original })
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/verdict", strings.NewReader(`{"result":"fail","reason":"Fix the footer","reviewer":"owner"}`)))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(time.Second)
	for {
		var taskStatus, runStatus string
		if err := d.store.Read(func(db *sql.DB) error {
			if err := db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&taskStatus); err != nil {
				return err
			}
			return db.QueryRow(`SELECT status FROM feedback_runs WHERE task_id=?`, taskID).Scan(&runStatus)
		}); err != nil {
			t.Fatal(err)
		}
		if taskStatus == "rework" && runStatus == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task=%q feedback=%q after timeout", taskStatus, runStatus)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBoundedFeedbackOutputKeepsUsefulTail(t *testing.T) {
	if got := boundedFeedbackOutput(strings.Repeat("x", 1300)); len(got) != 1200 {
		t.Fatalf("length = %d, want 1200", len(got))
	}
	if got := boundedFeedbackOutput("  useful error  \n"); got != "useful error" {
		t.Fatalf("output = %q", got)
	}
}

func TestFeedbackWorkingDirRejectsStaleTerminalDirectory(t *testing.T) {
	const project = "/projects/annapurna"
	if got := feedbackWorkingDir("/home/owner", project, project); got != project {
		t.Fatalf("working dir = %q, want repository %q", got, project)
	}
	if got := feedbackWorkingDir("/projects/annapurna/worktree", project, project); got != "/projects/annapurna/worktree" {
		t.Fatalf("working dir = %q, want session worktree", got)
	}
}

func TestOwnerFeedbackWaitsForLiveCodexTerminal(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	const sid = "33333333-3333-3333-3333-333333333333"
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state) VALUES(?,?,?,?,?,?,?,?,?)`, sid, "codex", "b", 0, 0, 1, "h", 1, "live"); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,owner_sid) VALUES(1,'impl','in_review',?)`, sid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT id FROM tasks WHERE owner_sid=?`, sid).Scan(&taskID)
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/task/"+strconv.FormatInt(taskID, 10)+"/verdict", strings.NewReader(`{"result":"fail","reason":"Test it internally","reviewer":"owner"}`)))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var taskStatus, runStatus, detail string
	if err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&taskStatus); err != nil {
			return err
		}
		return db.QueryRow(`SELECT status,detail FROM feedback_runs WHERE task_id=?`, taskID).Scan(&runStatus, &detail)
	}); err != nil {
		t.Fatal(err)
	}
	if taskStatus != "rework" || runStatus != "waiting" || !strings.Contains(detail, "active Codex terminal") {
		t.Fatalf("task=%q run=%q detail=%q", taskStatus, runStatus, detail)
	}
}
