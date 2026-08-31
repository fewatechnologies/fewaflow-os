package daemon

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnswerQuestionRejectsQuestionFromEndedTask(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO tasks(id,project_id,title,status) VALUES(1,1,'old','orphaned')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO questions(id,project_id,task_id,asked_at,question) VALUES(1,1,1,unixepoch(),'Old question')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/question/answer", strings.NewReader(`{"id":1,"answer":"yes"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("answer stale question = %d, want 409: %s", rec.Code, rec.Body.String())
	}
}
