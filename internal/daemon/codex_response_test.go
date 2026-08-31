package daemon

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReconcileCodexResponseStoresExactFinalAnswer(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	const sid = "codex-final-1"
	var taskID int64
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state) VALUES(?,'codex','b',0,0,1,'h',1,'live')`, sid); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,source,owner_sid,claimed_at) VALUES(1,'fix it','in_progress',?, ?,100)`, "chat:"+sid, sid)
		if err != nil {
			return err
		}
		taskID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO agents(task_id,sid,role,provider,state,last_activity_at) VALUES(?,?,'primary','codex','running',100)`, taskID, sid)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	dir := filepath.Join(root, "2026", "08", "11")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+sid+".jsonl")
	want := "Fixed and checked.\n\n- Login works\n- Tests pass"
	lines := []map[string]any{
		{"timestamp": "1970-01-01T00:03:20Z", "type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "phase": "commentary", "content": []map[string]string{{"type": "output_text", "text": "still working"}}}},
		{"timestamp": "1970-01-01T00:03:21Z", "type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "phase": "final_answer", "content": []map[string]string{{"type": "output_text", "text": want}}}},
	}
	var encoded []string
	for _, line := range lines {
		b, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		encoded = append(encoded, string(b))
	}
	if err := os.WriteFile(path, []byte(strings.Join(encoded, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	n, err := d.reconcileCodexResponses(root)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("completed=%d, want 1", n)
	}
	var status, body, agentState string
	if err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT status,body FROM tasks WHERE id=?`, taskID).Scan(&status, &body); err != nil {
			return err
		}
		return db.QueryRow(`SELECT state FROM agents WHERE task_id=?`, taskID).Scan(&agentState)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "in_review" || body != want || agentState != "ended" {
		t.Fatalf("status=%q body=%q agent=%q", status, body, agentState)
	}
}

func TestLatestCodexFinalIgnoresAlreadyRecordedResponse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	line := `{"timestamp":"2026-08-11T11:09:22.882Z","type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"same answer"}]}}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	response, _, err := latestCodexFinal(path, 0, "same answer")
	if err != nil {
		t.Fatal(err)
	}
	if response != "" {
		t.Fatalf("response=%q, want empty duplicate", response)
	}
}

func TestLatestCodexFinalDoesNotReuseAnswerBeforeSameSecondPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	oldFinal := `{"timestamp":"2026-08-11T11:09:22.100Z","type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"old answer"}]}}`
	newPrompt := `{"timestamp":"2026-08-11T11:09:22.900Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"please change one more thing"}]}}`
	if err := os.WriteFile(path, []byte(oldFinal+"\n"+newPrompt+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	response, _, err := latestCodexFinal(path, 1786446562, "")
	if err != nil {
		t.Fatal(err)
	}
	if response != "" {
		t.Fatalf("response=%q, want no answer after latest prompt", response)
	}
}

func TestReworkCanFinishWithSameFinalTextAfterNewPrompt(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	const sid = "codex-rework-same-final"
	const answer = "Fixed and checked."
	var taskID int64
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state) VALUES(?,'codex','b',0,0,1,'h',1,'live')`, sid); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,source,owner_sid,claimed_at) VALUES(1,'fix it','rework',?, ?,unixepoch())`, "chat:"+sid, sid)
		if err != nil {
			return err
		}
		taskID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO agents(task_id,sid,role,provider,state,result,last_activity_at) VALUES(?,?,'primary','codex','ended',?,unixepoch())`, taskID, sid, answer)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	body := `{"sid":"` + sid + `","provider":"codex","prompt":"please check it again"}`
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/session/prompt", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("prompt status=%d body=%s", rec.Code, rec.Body.String())
	}
	var result sql.NullString
	var state string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT state,result FROM agents WHERE task_id=?`, taskID).Scan(&state, &result)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "running" || result.Valid {
		t.Fatalf("state=%q result=%+v, want running with prior result cleared", state, result)
	}

	root := t.TempDir()
	dir := filepath.Join(root, "2026", "08", "11")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	promptAt := time.Now().Add(time.Second).UTC()
	finalAt := promptAt.Add(time.Second)
	lines := []map[string]any{
		{"timestamp": promptAt.Format(time.RFC3339Nano), "type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": "please check it again"}}}},
		{"timestamp": finalAt.Format(time.RFC3339Nano), "type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "phase": "final_answer", "content": []map[string]string{{"type": "output_text", "text": answer}}}},
	}
	var encoded []string
	for _, line := range lines {
		b, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		encoded = append(encoded, string(b))
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-"+sid+".jsonl"), []byte(strings.Join(encoded, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := d.reconcileCodexResponses(root); err != nil || n != 1 {
		t.Fatalf("completed=%d err=%v, want one completed rework", n, err)
	}
	var status, got string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status,body FROM tasks WHERE id=?`, taskID).Scan(&status, &got)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "in_review" || got != answer {
		t.Fatalf("status=%q body=%q", status, got)
	}
}
