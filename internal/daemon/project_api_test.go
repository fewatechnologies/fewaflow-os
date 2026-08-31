package daemon

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestRegisterProjectCreatesWorkspaceWithoutTask(t *testing.T) {
	d := newTestDaemon(t)
	root := t.TempDir()
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/project", strings.NewReader(`{"root_path":`+strconv.Quote(root)+`}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ProjectID int64 `json:"project_id"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil || body.ProjectID == 0 {
		t.Fatalf("body = %q err=%v", rec.Body.String(), err)
	}
	var projects, tasks int
	if err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT count(*) FROM projects`).Scan(&projects); err != nil {
			return err
		}
		return db.QueryRow(`SELECT count(*) FROM tasks`).Scan(&tasks)
	}); err != nil {
		t.Fatal(err)
	}
	if projects != 1 || tasks != 0 {
		t.Fatalf("projects=%d tasks=%d", projects, tasks)
	}
}
