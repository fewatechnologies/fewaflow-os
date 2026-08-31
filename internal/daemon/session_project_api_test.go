package daemon

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMoveSessionProjectMovesLiveChatAndCurrentTaskTogether(t *testing.T) {
	d := newTestDaemon(t)
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES
			(1,'old','/old',1,1,'Old'),(2,'new','/new',2,2,'New')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state)
			VALUES('chat-1','codex','b',0,0,1,'h',1,'live')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,owner_sid) VALUES(1,'working','in_progress','chat-1')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/session/chat-1/project", strings.NewReader(`{"project_id":2}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("move = %d: %s", rec.Code, rec.Body.String())
	}

	var sessionProject, taskProject int64
	if err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT project_id FROM sessions WHERE sid='chat-1'`).Scan(&sessionProject); err != nil {
			return err
		}
		return db.QueryRow(`SELECT project_id FROM tasks WHERE owner_sid='chat-1'`).Scan(&taskProject)
	}); err != nil {
		t.Fatal(err)
	}
	if sessionProject != 2 || taskProject != 2 {
		t.Fatalf("session project=%d task project=%d, want both 2", sessionProject, taskProject)
	}
}

func TestMoveSessionProjectRejectsUnknownProject(t *testing.T) {
	d := newTestDaemon(t)
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/session/missing/project", strings.NewReader(`{"project_id":99}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("move unknown = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}
