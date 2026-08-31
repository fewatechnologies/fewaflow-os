package daemon

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
	"github.com/fewatechnologies/fewaflow-os/internal/llm"
	"github.com/fewatechnologies/fewaflow-os/internal/master"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// newTestDaemon builds a daemon against a temp store and a temp capability
// root, with NO background goroutines started (no reaper/refresher ticker
// leakage between tests) -- tests exercise d.mux directly via httptest,
// never binding a real port.
func newTestDaemon(t *testing.T) *daemon {
	t.Helper()
	capfile.SetRoot(t.TempDir())
	s, err := store.Open(filepath.Join(t.TempDir(), "fewaflow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	d := newDaemon(s, Config{Addr: "127.0.0.1:4601", DBPath: "unused-in-tests"})
	t.Cleanup(func() { d.writer.Stop() })
	return d
}

// mustListen binds addr and fails the test if it can't -- used to occupy a
// port so Preflight has something real to collide with.
func mustListen(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

// seedTestProject inserts the one project row referenced by the fixed
// project_id=1 used across these tests.
func seedTestProject(t *testing.T, s *store.Store) {
	t.Helper()
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'t','/p',1,1,'t')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHealthzReportsSchemaAndPort(t *testing.T) {
	d := newTestDaemon(t)
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("healthz = %d, want 200", rec.Code)
	}

	var body healthzResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("healthz body not valid JSON: %v", err)
	}
	if body.Addr != "127.0.0.1:4601" {
		t.Fatalf("addr = %q, want 127.0.0.1:4601", body.Addr)
	}
	if body.SchemaVersion != store.SchemaVersion {
		t.Fatalf("schema_version = %d, want %d", body.SchemaVersion, store.SchemaVersion)
	}
	if body.Degraded {
		t.Fatal("a healthy daemon must report degraded=false")
	}
}

// SessionStart re-fires on `/clear` (spec §12.1 blocker #5), so POST
// /session must be idempotent: the same sid arriving twice must not error
// and must not duplicate the row.
func TestSessionUpsertIsIdempotent(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)

	body := `{"sid":"sid1","provider":"codex","boot_id":"b","pid":1,"pid_starttime":1,"pgid":1,"host":"h","project_id":1}`
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/session", strings.NewReader(body))
		d.mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("POST /session attempt %d = %d, want 200: %s", i, rec.Code, rec.Body.String())
		}
	}

	var count int
	var provider string
	err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*), provider FROM sessions WHERE sid='sid1'`).Scan(&count, &provider)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("sessions rows for sid1 = %d, want exactly 1 (idempotent upsert)", count)
	}
	if provider != "codex" {
		t.Fatalf("session provider = %q, want codex", provider)
	}
}

func TestSessionEndMarksSessionDead(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state) VALUES('sid-end','codex','b',0,0,1,'h',1,'live')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/session-end", strings.NewReader(`{"sid":"sid-end"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /session-end = %d: %s", rec.Code, rec.Body.String())
	}
	var state string
	if err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT state FROM sessions WHERE sid='sid-end'`).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "dead" {
		t.Fatalf("state = %q, want dead", state)
	}
}

func TestSessionPromptCreatesOneTaskAndAgentPerLiveSession(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	start := `{"sid":"codex-prompt-1","provider":"codex","boot_id":"b","pid":0,"pid_starttime":0,"pgid":1,"host":"h","project_id":1}`
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/session", strings.NewReader(start)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /session = %d: %s", rec.Code, rec.Body.String())
	}

	body := `{"sid":"codex-prompt-1","provider":"codex","model":"gpt-5.6","prompt":"  Fix   the  checkout  error\nwith a regression test  "}`
	for i := 0; i < 2; i++ {
		rec = httptest.NewRecorder()
		d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/session/prompt", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /session/prompt attempt %d = %d: %s", i, rec.Code, rec.Body.String())
		}
	}

	var taskCount, agentCount int
	var title, status, owner, provider, activity string
	if err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT count(*), title, status, owner_sid FROM tasks`).Scan(&taskCount, &title, &status, &owner); err != nil {
			return err
		}
		return db.QueryRow(`SELECT count(*), provider, activity_source FROM agents`).Scan(&agentCount, &provider, &activity)
	}); err != nil {
		t.Fatal(err)
	}
	if taskCount != 1 || title != "Fix the checkout error with a regression test" || status != "in_progress" || owner != "codex-prompt-1" {
		t.Fatalf("task count=%d title=%q status=%q owner=%q", taskCount, title, status, owner)
	}
	if agentCount != 1 || provider != "codex" || activity != "hook" {
		t.Fatalf("agent count=%d provider=%q activity=%q", agentCount, provider, activity)
	}
}

func seedTerminalReviewTask(t *testing.T, d *daemon, sid string) int64 {
	t.Helper()
	seedTestProject(t, d.store)
	var taskID int64
	if err := d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state)
			VALUES(?,'codex','b',0,0,1,'h',1,'live')`, sid); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO tasks(project_id,title,status,source,owner_sid,claimed_at)
			VALUES(1,'ready terminal task','in_review',?, ?,unixepoch())`, "chat:"+sid, sid)
		if err != nil {
			return err
		}
		taskID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO agents(task_id,sid,name,role,provider,state,result,ended_at)
			VALUES(?,?,'Codex chat','primary','codex','ended','Ready for review',unixepoch())`, taskID, sid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return taskID
}

func TestSessionPromptTerminalApproveCompletesOwnedReviewCard(t *testing.T) {
	d := newTestDaemon(t)
	const sid = "terminal-approve"
	taskID := seedTerminalReviewTask(t, d, sid)

	rec := httptest.NewRecorder()
	body := `{"sid":"` + sid + `","provider":"codex","prompt":"Looks good to me!"}`
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/session/prompt", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var status string
	var agentState, result string
	if err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
			return err
		}
		return db.QueryRow(`SELECT state,result FROM agents WHERE task_id=?`, taskID).Scan(&agentState, &result)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "done" || agentState != "ended" || result != "Ready for review" {
		t.Fatalf("status=%q agent state=%q result=%q", status, agentState, result)
	}
}

func TestSessionPromptTerminalRequestChangesPreservesReason(t *testing.T) {
	d := newTestDaemon(t)
	const sid = "terminal-request-changes"
	taskID := seedTerminalReviewTask(t, d, sid)

	rec := httptest.NewRecorder()
	body := `{"sid":"` + sid + `","provider":"claude","prompt":"request changes: keep the total visible\nand add a regression test"}`
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/session/prompt", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var status, reason, agentState string
	var agentResult sql.NullString
	if err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT status,body FROM tasks WHERE id=?`, taskID).Scan(&status, &reason); err != nil {
			return err
		}
		return db.QueryRow(`SELECT state,result FROM agents WHERE task_id=?`, taskID).Scan(&agentState, &agentResult)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "rework" || reason != "keep the total visible\nand add a regression test" || agentState != "running" || agentResult.Valid {
		t.Fatalf("status=%q reason=%q agentState=%q agentResult=%+v", status, reason, agentState, agentResult)
	}
}

func TestSessionPromptTerminalVerdictDoesNotCreateJunkTask(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO sessions(sid,provider,boot_id,pid,pid_starttime,pgid,host,project_id,state)
			VALUES('terminal-no-review','codex','b',0,0,1,'h',1,'live')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/session/prompt", strings.NewReader(`{"sid":"terminal-no-review","provider":"codex","prompt":"approve"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var count int
	if err := d.store.Read(func(db *sql.DB) error { return db.QueryRow(`SELECT count(*) FROM tasks`).Scan(&count) }); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("tasks=%d, want no junk approval task", count)
	}
}

func TestTerminalReviewDirectiveIsExplicit(t *testing.T) {
	tests := []struct {
		prompt, result, reason string
		matched, wantErr       bool
	}{
		{"approve", "pass", "", true, false},
		{"/fw approve", "pass", "", true, false},
		{"request changes: fix the footer", "fail", "fix the footer", true, false},
		{"/fw request-changes fix the footer", "fail", "fix the footer", true, false},
		{"request changes:", "", "", true, true},
		{"request changes", "", "", false, false},
		{"request changes should require a reason", "", "", false, false},
		{"please discuss the approve workflow", "", "", false, false},
		{"request changeset naming", "", "", false, false},
	}
	for _, tc := range tests {
		result, reason, matched, err := terminalReviewDirective(tc.prompt)
		if result != tc.result || reason != tc.reason || matched != tc.matched || (err != nil) != tc.wantErr {
			t.Errorf("prompt=%q result=%q reason=%q matched=%v err=%v", tc.prompt, result, reason, matched, err)
		}
	}
}

func TestTaskTitleFromPromptKeepsOnlyIDERequest(t *testing.T) {
	prompt := "# Context from my IDE setup:\n## Active file: app-web-updates.md\n## Open tabs: notes.md\n## My request: no need to open emulator for now, just fix the login"
	got := taskTitleFromPrompt(prompt)
	want := "no need to open emulator for now, just fix the login"
	if got != want {
		t.Fatalf("taskTitleFromPrompt = %q, want %q", got, want)
	}
}

func TestTaskTitleFromPromptPreservesNormalMyRequestText(t *testing.T) {
	prompt := "Update the document to include the literal heading My request: and keep the rest"
	if got := taskTitleFromPrompt(prompt); got != prompt {
		t.Fatalf("taskTitleFromPrompt = %q, want normal prompt preserved", got)
	}
}

func TestHookEnqueuesEvent(t *testing.T) {
	d := newTestDaemon(t)
	body := `{"sid":"sid1","kind":"tool_use","text":"git status"}`
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/hook", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("POST /hook = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	d.writer.Flush()

	var count int
	err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM events WHERE sid='sid1' AND kind='tool_use'`).Scan(&count)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("events rows for the enqueued hook = %d, want 1", count)
	}
}

func TestSupervisorTickRequeuesStaleAgentsInEnforceMode(t *testing.T) {
	d := newTestDaemon(t)

	err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'p','/p',1,1,'P')`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE gates SET mode='enforce' WHERE name='supervisor-revive'`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "stale task", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if _, err := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer"); err != nil {
		t.Fatal(err)
	}
	// CORRECTION 1: mark the task in_progress -- Requeue's status guard
	// (added after this plan was written) requires this, since a fresh
	// task defaults to 'unclaimed' and Requeue no-ops on anything but
	// 'in_progress'.
	err = d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// CORRECTION 2: backdate the agent's started_at past the stall window
	// -- FindStale's age floor (also added after this plan was written)
	// means a brand-new agent (age ~0s) is never flagged stale, regardless
	// of events. Use the same backdating technique already established
	// elsewhere in this codebase's test suite (see
	// internal/store/agents_test.go's TestBumpRestartCountWindowExpiry and
	// internal/daemon/supervisor_test.go's TestFindStaleFlagsAgentWithNoRecentEvents).
	err = d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE agents SET started_at=started_at-500 WHERE task_id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	restoreLLM := master.SetLLMRunnerForTesting(func(prompt string, opts llm.RunOpts) (string, error) {
		b, _ := json.Marshal(struct {
			ExpectedOutput string `json:"expected_output"`
			Complexity     string `json:"complexity"`
		}{ExpectedOutput: "x", Complexity: "standard"})
		return string(b), nil
	})
	defer restoreLLM()

	if err := d.tickSupervisorOnce(480); err != nil {
		t.Fatal(err)
	}

	var status string
	err = d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "unclaimed" {
		t.Fatalf("status=%q, want unclaimed after a supervisor tick requeues it", status)
	}
}

// TestSupervisorTickClassifiesUnhealthyAgent confirms tickSupervisorOnce
// runs BOTH halves of the readiness split: FindStale (silence) and
// FindUnhealthy+ReviveWithDiagnosis (producing-but-stuck). An agent with
// recent 'error' events is invisible to FindStale but must be classified
// and diagnosed by the second sweep.
func TestSupervisorTickClassifiesUnhealthyAgent(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)

	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, err := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}
	err = d.store.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID); err != nil {
			return err
		}
		// Backdate past the stale window, same as FindStale's own age floor
		// requires -- FindUnhealthy shares the same age check.
		if _, err := tx.Exec(`UPDATE agents SET started_at=started_at-500 WHERE id=?`, agentID); err != nil {
			return err
		}
		for i := 0; i < 3; i++ {
			if _, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'error','permission denied', unixepoch())`,
				taskID, "sid-1"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := d.tickSupervisorOnce(480); err != nil {
		t.Fatal(err)
	}

	var sig string
	err = d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT IFNULL(last_stall_signature,'') FROM agents WHERE id=?`, agentID).Scan(&sig)
	})
	if err != nil {
		t.Fatal(err)
	}
	if sig != "repeated_error" {
		t.Fatalf("last_stall_signature=%q, want repeated_error -- tickSupervisorOnce must call FindUnhealthy+ReviveWithDiagnosis, not just FindStale", sig)
	}
}

// TestSupervisorEventReachesLiveSSEClient proves a supervisor-logged event
// (e.g. "supervisor.would_requeue" from a shadow-mode Requeue call) actually
// reaches a connected /events client, live -- not just the events table.
// The ONLY path that pushes a row to a browser over SSE is Writer.Enqueue ->
// Writer.commit -> onFlush -> d.broadcastEvent -> d.broadcast; a direct
// store.Write INSERT (what the supervisor package used before this fix)
// bypasses all of that and is invisible to a connected client, even though
// the row lands in the DB. This test drives a REAL SSE connection against a
// real httptest server, not just a DB read, so that gap can't silently
// return.
func TestSupervisorEventReachesLiveSSEClient(t *testing.T) {
	d := newTestDaemon(t)
	seedTestProject(t, d.store)

	taskID, _ := d.store.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, err := d.store.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}

	ts := httptest.NewServer(d.mux)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)

	// Wait for the server to actually register this client's channel in
	// d.sseClients before triggering the event below -- otherwise there is a
	// race where Requeue's broadcast fires before the handler has gotten far
	// enough to receive it, which would fail the test for the wrong reason.
	deadline := time.Now().Add(2 * time.Second)
	for {
		d.sseMu.Lock()
		n := len(d.sseClients)
		d.sseMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SSE client never registered in d.sseClients")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// supervisor-revive defaults to 'shadow' mode (migration 006), so this
	// logs "supervisor.would_requeue" via logSupervisorEvent without needing
	// to mock the LLM or flip any gate.
	if _, err := Requeue(d.store, d.writer, sa); err != nil {
		t.Fatal(err)
	}

	type readResult struct {
		line string
		err  error
	}
	lineCh := make(chan readResult, 1)
	go func() {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				lineCh <- readResult{"", err}
				return
			}
			if strings.HasPrefix(line, "data: ") {
				lineCh <- readResult{line, nil}
				return
			}
		}
	}()

	select {
	case res := <-lineCh:
		if res.err != nil {
			t.Fatalf("reading SSE stream: %v", res.err)
		}
		if !strings.Contains(res.line, "supervisor.would_requeue") {
			t.Fatalf("SSE frame = %q, want it to contain supervisor.would_requeue", res.line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the supervisor event to reach the connected SSE client -- " +
			"logSupervisorEvent must route through Writer.Enqueue (the live broadcast path), " +
			"not a raw store.Write INSERT, or it never reaches a connected dashboard")
	}
}
