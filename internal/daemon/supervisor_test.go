package daemon

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/llm"
	"github.com/fewatechnologies/fewaflow-os/internal/master"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	err = s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'p','/p',1,1,'P')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newTestWriter starts a Writer against s so tests can route supervisor
// events through the same live-delivery path production code uses
// (logSupervisorEvent now calls w.Enqueue, not a raw store.Write INSERT).
// Stopped via t.Cleanup, which runs before newTestStore's own s.Close()
// cleanup since it's registered later (t.Cleanup is LIFO).
func newTestWriter(t *testing.T, s *store.Store) *Writer {
	t.Helper()
	w := NewWriter(s)
	t.Cleanup(w.Stop)
	return w
}

func TestFindStaleFlagsAgentWithNoRecentEvents(t *testing.T) {
	s := newTestStore(t)
	taskID, err := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	agentID, err := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}
	// No events row inserted at all. Backdate started_at past the stall
	// window so this agent is "old enough" to be judged on silence alone --
	// isolates the "no recent events" branch from the age-floor branch
	// (a brand-new agent with zero elapsed time must NOT be flagged, per
	// FindStale's floor -- see TestFindStaleRespectsAgeFloor below).
	err = s.Write(func(tx *sql.Tx) error {
		_, e := tx.Exec(`UPDATE agents SET started_at=started_at-500 WHERE id=?`, agentID)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}

	stale, err := FindStale(s, 480)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 1 || stale[0].AgentID != agentID || stale[0].TaskID != taskID {
		t.Fatalf("stale=%+v, want exactly agent %d/task %d", stale, agentID, taskID)
	}
}

func TestFindStaleRespectsAgeFloor(t *testing.T) {
	s := newTestStore(t)
	taskID, err := s.CreateTask(store.NewTask{ProjectID: 1, Title: "just started", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer"); err != nil {
		t.Fatal(err)
	}
	// No backdating -- started_at is "now." No events either. Without the
	// age floor, this would be flagged stale immediately; with it, a
	// brand-new agent must get a real chance to produce output first.

	stale, err := FindStale(s, 480)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 0 {
		t.Fatalf("stale=%+v, want none -- a brand-new agent must not be flagged before the stall window elapses", stale)
	}
}

func TestFindStaleSkipsAgentWithRecentEvent(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "healthy task", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if _, err := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer"); err != nil {
		t.Fatal(err)
	}
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'tool_use','editing file', unixepoch())`, taskID, "sid-1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	stale, err := FindStale(s, 480)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 0 {
		t.Fatalf("stale=%+v, want none", stale)
	}
}

func TestFindStaleSkipsFinishedAgents(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "done task", Gear: 1, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE agents SET state='done' WHERE id=?`, agentID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	stale, err := FindStale(s, 480)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 0 {
		t.Fatalf("stale=%+v, want none (agent already finished)", stale)
	}
}

func fakeLLMForDaemonTests(t *testing.T) func() {
	t.Helper()
	return master.SetLLMRunnerForTesting(func(prompt string, opts llm.RunOpts) (string, error) {
		b, _ := json.Marshal(struct {
			ExpectedOutput string `json:"expected_output"`
			Complexity     string `json:"complexity"`
		}{ExpectedOutput: "migration completes for all tenants", Complexity: "standard"})
		return string(b), nil
	})
}

func TestRequeueInShadowModeOnlyLogs(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}
	w := newTestWriter(t, s)

	// supervisor-revive defaults to 'shadow' per migration 006.
	action, err := Requeue(s, w, sa)
	if err != nil {
		t.Fatal(err)
	}
	if action != "shadow-logged" {
		t.Fatalf("action=%q, want shadow-logged", action)
	}

	var status string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "in_progress" {
		t.Fatalf("status=%q, want unchanged 'in_progress' -- shadow mode must not requeue for real", status)
	}
}

func TestRequeueTripsCircuitBreakerAndEscalates(t *testing.T) {
	s := newTestStore(t)
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE gates SET mode='enforce' WHERE name='supervisor-revive'`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}
	w := newTestWriter(t, s)

	restore := fakeLLMForDaemonTests(t)
	defer restore()

	origLLMNotify, origShellNotify := llmNotify, shellNotify
	llmNotify = func(string) error { return nil }
	shellNotify = func(string) error { return nil }
	defer func() { llmNotify, shellNotify = origLLMNotify, origShellNotify }()

	var lastAction string
	for i := 0; i < 3; i++ {
		// Each non-tripped Requeue call moves the task off 'in_progress'
		// (RequeueForRevival sets it back to 'unclaimed'), and the new
		// status guard would otherwise skip every call after the first.
		// Reset to 'in_progress' before each attempt to simulate the task
		// being reclaimed and stalling again -- what must actually happen
		// in production for the breaker to see repeated revivals of the
		// same task.
		if err := s.Write(func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		lastAction, err = Requeue(s, w, sa)
		if err != nil {
			t.Fatal(err)
		}
	}
	if lastAction != "escalated" {
		t.Fatalf("action on the 3rd trip=%q, want escalated", lastAction)
	}

	var status string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "blocked" {
		t.Fatalf("status=%q, want blocked once escalated", status)
	}
}

func TestRequeueSkipsTaskNoLongerInProgress(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "already finished", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	// Simulate the task having completed via a separate path while its
	// agent row (never written away from 'running' by any production code)
	// still looks like it's actively working.
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='done' WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}
	w := newTestWriter(t, s)

	action, err := Requeue(s, w, sa)
	if err != nil {
		t.Fatal(err)
	}
	if action != "skipped-terminal" {
		t.Fatalf("action=%q, want skipped-terminal", action)
	}

	var status string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "done" {
		t.Fatalf("status=%q, want unchanged 'done' -- Requeue must not clobber a task that finished via another path", status)
	}
}

func TestFindUnhealthySkipsAgentWithNoRecentEvents(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	// Zero events -- this is FindStale's job (silence), not FindUnhealthy's.
	// Backdate started_at past the stall window so this agent is judged on
	// the events check alone, isolated from the age floor both detectors share.
	err := s.Write(func(tx *sql.Tx) error {
		_, e := tx.Exec(`UPDATE agents SET started_at=started_at-500 WHERE id=?`, agentID)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}

	unhealthy, err := FindUnhealthy(s, 480)
	if err != nil {
		t.Fatal(err)
	}
	if len(unhealthy) != 0 {
		t.Fatalf("unhealthy=%+v, want none -- pure silence is FindStale's case", unhealthy)
	}
}

func TestFindUnhealthyFlagsAgentWithRecentEvents(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	err := s.Write(func(tx *sql.Tx) error {
		// Backdate started_at past the stall window -- without this, FindUnhealthy's
		// age-floor condition (elapsed > staleAfterSeconds) never trips for a
		// just-registered agent, same age-floor discipline FindStale's own tests use.
		if _, e := tx.Exec(`UPDATE agents SET started_at=started_at-500 WHERE id=?`, agentID); e != nil {
			return e
		}
		_, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'error','permission denied', unixepoch())`, taskID, "sid-1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	unhealthy, err := FindUnhealthy(s, 480)
	if err != nil {
		t.Fatal(err)
	}
	if len(unhealthy) != 1 || unhealthy[0].AgentID != agentID {
		t.Fatalf("unhealthy=%+v, want exactly agent %d", unhealthy, agentID)
	}
}

// TestFindUnhealthyIgnoresSupervisorsOwnEvents guards against the
// supervisor's own diagnostic rows (logSupervisorEvent) counting as "recent
// activity" -- otherwise a task whose ONLY recent event is the supervisor's
// own logging (e.g. a shadow-mode "supervisor.would_requeue") would be
// picked up by FindUnhealthy even though no real progress or error signal
// exists to classify.
func TestFindUnhealthyIgnoresSupervisorsOwnEvents(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	err := s.Write(func(tx *sql.Tx) error {
		if _, e := tx.Exec(`UPDATE agents SET started_at=started_at-500 WHERE id=?`, agentID); e != nil {
			return e
		}
		_, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'supervisor.would_requeue','', unixepoch())`, taskID, "sid-1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	unhealthy, err := FindUnhealthy(s, 480)
	if err != nil {
		t.Fatal(err)
	}
	if len(unhealthy) != 0 {
		t.Fatalf("unhealthy=%+v, want none -- the supervisor's own logged event must not count as recent activity", unhealthy)
	}
}

func TestClassifyStallRepeatedError(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}

	err := s.Write(func(tx *sql.Tx) error {
		for i := 0; i < 3; i++ {
			if _, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'error','connection refused', unixepoch())`, taskID, "sid-1"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	sig, diag, err := ClassifyStall(s, sa, 480)
	if err != nil {
		t.Fatal(err)
	}
	if sig != StallRepeatedError {
		t.Fatalf("sig=%q, want %q", sig, StallRepeatedError)
	}
	if diag != "connection refused" {
		t.Fatalf("diag=%q, want the last error's text", diag)
	}
}

// TestClassifyStallIgnoresSupervisorsOwnEvents guards against the
// supervisor's own logged row (e.g. from a PRIOR tick's shadow-mode
// logging) displacing a real error out of classifyRepeatedError's
// fixed-size tail -- 3 genuine 'error' events followed by the supervisor's
// own diagnostic row must still classify as repeated_error, not "healthy".
func TestClassifyStallIgnoresSupervisorsOwnEvents(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}

	// Distinct (non-tied) timestamps: the 3 real errors strictly precede the
	// supervisor's own row, so ORDER BY at ASC places it last regardless of
	// any id tiebreak -- this isolates the kind-exclusion fix from the
	// separate id-tiebreak fix covered by TestClassifyStallOrdersSameSecondEventsByID.
	now := time.Now().Unix()
	err := s.Write(func(tx *sql.Tx) error {
		for i := int64(0); i < 3; i++ {
			if _, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'error','connection refused',?)`,
				taskID, "sid-1", now-3+i); err != nil {
				return err
			}
		}
		// Chronologically after the real errors -- simulates the
		// supervisor's own logging from an earlier tick landing in the
		// same task's event stream.
		_, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'supervisor.would_requeue','',?)`, taskID, "sid-1", now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	sig, diag, err := ClassifyStall(s, sa, 480)
	if err != nil {
		t.Fatal(err)
	}
	if sig != StallRepeatedError {
		t.Fatalf("sig=%q, want %q -- the supervisor's own logged event must not mask 3 real repeated errors as healthy", sig, StallRepeatedError)
	}
	if diag != "connection refused" {
		t.Fatalf("diag=%q, want the last REAL error's text, not the supervisor's own row", diag)
	}
}

// TestClassifyStallOrdersSameSecondEventsByID guards the ORDER BY at ASC,
// id ASC tiebreaker: events.at is second-granularity, and this codebase's
// own convention (001_init.sql: "NEVER cursor on a timestamp") is that id
// is the real cursor for ordering ties. All 3 events below share the exact
// same second -- only their insertion order (id) distinguishes them.
func TestClassifyStallOrdersSameSecondEventsByID(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}

	now := time.Now().Unix()
	err := s.Write(func(tx *sql.Tx) error {
		for _, text := range []string{"first failure", "second failure", "third failure"} {
			if _, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'error',?,?)`,
				taskID, "sid-1", text, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	sig, diag, err := ClassifyStall(s, sa, 480)
	if err != nil {
		t.Fatal(err)
	}
	if sig != StallRepeatedError {
		t.Fatalf("sig=%q, want %q", sig, StallRepeatedError)
	}
	if diag != "third failure" {
		t.Fatalf("diag=%q, want %q -- same-second events must sort by id (insertion order), not be left unordered", diag, "third failure")
	}
}

func TestClassifyStallHealthyProgressReturnsEmpty(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "healthy task", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}

	err := s.Write(func(tx *sql.Tx) error {
		kinds := []string{"tool_use", "tool_use", "tool_use"}
		for i, k := range kinds {
			if _, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,?,?, unixepoch())`,
				taskID, "sid-1", k, fmt.Sprintf("editing file %d", i)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	sig, _, err := ClassifyStall(s, sa, 480)
	if err != nil {
		t.Fatal(err)
	}
	if sig != "" {
		t.Fatalf("sig=%q, want empty -- distinct tool_use events are real progress, not a stall", sig)
	}
}

func TestReviveWithDiagnosisFoldsSignatureIntoContext(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}

	err := s.Write(func(tx *sql.Tx) error {
		// requeueWithDiagnosis mirrors Requeue's terminal-status guard, so
		// (unlike the plan's literal snippet) this must look like a task
		// actually being revived, not one that's still sitting 'unclaimed'.
		if _, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE gates SET mode='enforce' WHERE name='supervisor-revive'`)
		if err != nil {
			return err
		}
		for i := 0; i < 3; i++ {
			if _, err := tx.Exec(`INSERT INTO events(project_id, task_id, sid, kind, text, at) VALUES(1,?,?,'error','disk full', unixepoch())`, taskID, "sid-1"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	restore := fakeLLMForDaemonTests(t)
	defer restore()
	w := newTestWriter(t, s)

	action, err := ReviveWithDiagnosis(s, w, sa, 480)
	if err != nil {
		t.Fatal(err)
	}
	if action != "requeued" {
		t.Fatalf("action=%q, want requeued", action)
	}

	var sig, body string
	err = s.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT IFNULL(last_stall_signature,'') FROM agents WHERE id=?`, agentID).Scan(&sig); err != nil {
			return err
		}
		return db.QueryRow(`SELECT IFNULL(body,'') FROM tasks WHERE id=?`, taskID).Scan(&body)
	})
	if err != nil {
		t.Fatal(err)
	}
	if sig != "repeated_error" {
		t.Fatalf("last_stall_signature=%q, want repeated_error", sig)
	}
	if !strings.Contains(body, "repeated_error") || !strings.Contains(body, "disk full") {
		t.Fatalf("body=%q, want it to mention the signature and diagnostic", body)
	}
}

func TestRequeueBlocksWithDistinctReasonWhenMasterUnavailable(t *testing.T) {
	s := newTestStore(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: 1, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	sa := staleAgent{AgentID: agentID, TaskID: taskID, SID: "sid-1"}
	w := newTestWriter(t, s)

	err := s.Write(func(tx *sql.Tx) error {
		// The plan's snippet omits this, but Requeue's very first check is
		// "status must be in_progress" (TestRequeueSkipsTaskNoLongerInProgress
		// above) -- a freshly created task defaults to 'unclaimed', so without
		// this the call below returns skipped-terminal before ever reaching
		// master.Decompose.
		if _, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=?`, taskID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE gates SET mode='enforce' WHERE name='supervisor-revive'`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < store.MasterBreakerTripThreshold; i++ {
		if _, err := s.BumpMasterBreaker("error"); err != nil {
			t.Fatal(err)
		}
	}

	origLLMNotify, origShellNotify := llmNotify, shellNotify
	var notified string
	llmNotify = func(msg string) error { notified = msg; return nil }
	shellNotify = func(string) error { return nil }
	defer func() { llmNotify, shellNotify = origLLMNotify, origShellNotify }()

	action, err := Requeue(s, w, sa)
	if err != nil {
		t.Fatal(err)
	}
	if action != "master_unavailable" {
		t.Fatalf("action=%q, want master_unavailable", action)
	}
	w.Flush() // logSupervisorEventWithText now enqueues async -- flush before reading events below

	var status string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "blocked" {
		t.Fatalf("status=%q, want blocked", status)
	}

	var text string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT text FROM events WHERE task_id=? AND kind='master.breaker_tripped'`, taskID).Scan(&text)
	})
	if err != nil {
		t.Fatal(err)
	}
	if text == "" {
		t.Fatal("master.breaker_tripped event text is empty, want a legible reason (e.g. grepped or shown in the Supervisor tab feed)")
	}

	if notified == "" {
		t.Fatal("notifyOwner was not called -- a master_unavailable block must ping the owner like the escalation branch does")
	}
}
