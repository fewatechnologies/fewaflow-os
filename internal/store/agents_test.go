package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

func TestRegisterAgentInsertsRow(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, err := s.CreateTask(NewTask{ProjectID: p, Title: "impl work", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.RegisterAgent(taskID, "sid-1", "implementer-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected a non-zero agent id")
	}

	var name, role string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT name, role FROM agents WHERE id=?`, id).Scan(&name, &role)
	})
	if err != nil {
		t.Fatal(err)
	}
	if name != "implementer-1" || role != "implementer" {
		t.Fatalf("got name=%q role=%q", name, role)
	}
}

func TestRegisterAgentAllowsMultiplePerTask(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "reworked task", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if _, err := s.RegisterAgent(taskID, "sid-1", "attempt-1", "implementer"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterAgent(taskID, "sid-2", "attempt-2", "implementer"); err != nil {
		t.Fatal(err)
	}
	var n int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM agents WHERE task_id=?`, taskID).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("agents for task = %d, want 2 (one per rework attempt)", n)
	}
}

func TestSetAgentStepsStoresList(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")

	if err := s.SetAgentSteps(agentID, []string{"Read code", "Write test", "Implement"}); err != nil {
		t.Fatal(err)
	}
	var stepsJSON string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT steps_json FROM agents WHERE id=?`, agentID).Scan(&stepsJSON)
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal([]byte(stepsJSON), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != "Read code" || got[2] != "Implement" {
		t.Fatalf("got %v", got)
	}
}

func TestSetAgentStepsRejectsUnknownAgent(t *testing.T) {
	s, _ := newStoreWithProject(t)
	if err := s.SetAgentSteps(9999, []string{"a"}); err != ErrAgentNotFound {
		t.Fatalf("err = %v, want ErrAgentNotFound", err)
	}
}

func TestAdvanceAgentStepIncrementsCount(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err := s.SetAgentSteps(agentID, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}

	if err := s.AdvanceAgentStep(agentID, ""); err != nil {
		t.Fatal(err)
	}
	var stepsDone int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT steps_done FROM agents WHERE id=?`, agentID).Scan(&stepsDone)
	})
	if err != nil {
		t.Fatal(err)
	}
	if stepsDone != 1 {
		t.Fatalf("steps_done = %d, want 1", stepsDone)
	}
}

func TestAdvanceAgentStepCapsAtLength(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err := s.SetAgentSteps(agentID, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 5; i++ { // advance far past the declared length
		if err := s.AdvanceAgentStep(agentID, ""); err != nil {
			t.Fatal(err)
		}
	}
	var stepsDone int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT steps_done FROM agents WHERE id=?`, agentID).Scan(&stepsDone)
	})
	if err != nil {
		t.Fatal(err)
	}
	if stepsDone != 2 {
		t.Fatalf("steps_done = %d, want capped at 2", stepsDone)
	}
}

func TestAdvanceAgentStepBeforeStepsDeclaredIsNoOp(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")

	if err := s.AdvanceAgentStep(agentID, "feature/x"); err != nil {
		t.Fatal(err)
	}
	var stepsDone int
	var branch string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT steps_done, COALESCE(branch,'') FROM agents WHERE id=?`, agentID).Scan(&stepsDone, &branch)
	})
	if err != nil {
		t.Fatal(err)
	}
	if stepsDone != 0 {
		t.Fatalf("steps_done = %d, want 0 (no steps declared yet)", stepsDone)
	}
	if branch != "feature/x" {
		t.Fatalf("branch = %q, want feature/x (branch updates independently of steps)", branch)
	}
}

func TestAdvanceAgentStepUpdatesBranch(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err := s.SetAgentSteps(agentID, []string{"a"}); err != nil {
		t.Fatal(err)
	}

	if err := s.AdvanceAgentStep(agentID, "feature/y"); err != nil {
		t.Fatal(err)
	}
	var branch string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT COALESCE(branch,'') FROM agents WHERE id=?`, agentID).Scan(&branch)
	})
	if err != nil {
		t.Fatal(err)
	}
	if branch != "feature/y" {
		t.Fatalf("branch = %q, want feature/y", branch)
	}
}

func TestAdvanceAgentStepRejectsUnknownAgent(t *testing.T) {
	s, _ := newStoreWithProject(t)
	if err := s.AdvanceAgentStep(9999, ""); err != ErrAgentNotFound {
		t.Fatalf("err = %v, want ErrAgentNotFound", err)
	}
}

func TestBumpRestartCountWindowAndTrip(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, err := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}

	// Three bumps inside a 600s window: count climbs 1, 2, 3 and trips on the third.
	for i, wantTripped := range []bool{false, false, true} {
		count, tripped, err := s.BumpRestartCount(agentID, 600)
		if err != nil {
			t.Fatal(err)
		}
		if count != i+1 {
			t.Fatalf("bump %d: count=%d, want %d", i, count, i+1)
		}
		if tripped != wantTripped {
			t.Fatalf("bump %d: tripped=%v, want %v", i, tripped, wantTripped)
		}
	}

	if err := s.ResetRestartCount(agentID); err != nil {
		t.Fatal(err)
	}
	count, tripped, err := s.BumpRestartCount(agentID, 600)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || tripped {
		t.Fatalf("after reset: count=%d tripped=%v, want 1 false", count, tripped)
	}
}

func TestBumpRestartCountWindowExpiry(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, err := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}

	// Two bumps inside the window: count climbs to 2, accumulating state that
	// a buggy time-based expiry could fail to reset.
	for i, want := range []int{1, 2} {
		count, tripped, err := s.BumpRestartCount(agentID, 600)
		if err != nil {
			t.Fatal(err)
		}
		if count != want || tripped {
			t.Fatalf("bump %d: count=%d tripped=%v, want %d false", i, count, tripped, want)
		}
	}

	// Backdate restart_window_start to simulate the 600s window having elapsed,
	// WITHOUT touching restart_count -- this isolates the time-based expiry
	// branch (windowStart.Valid == true but stale) from the NULL-check branch.
	err = s.Write(func(tx *sql.Tx) error {
		_, e := tx.Exec(`UPDATE agents SET restart_window_start=restart_window_start-700 WHERE id=?`, agentID)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}

	// Next bump: windowStart is valid but 700s stale against a 600s window ->
	// must expire via the time-based branch, resetting count to 1 (not 3).
	count, tripped, err := s.BumpRestartCount(agentID, 600)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || tripped {
		t.Fatalf("after window elapsed: count=%d tripped=%v, want 1 false (time-based re-arm)", count, tripped)
	}
}

func TestSetComplexity(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "add invoice tax field", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, _ := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")

	if err := s.SetComplexity(agentID, "standard"); err != nil {
		t.Fatal(err)
	}
	var got string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT complexity FROM agents WHERE id=?`, agentID).Scan(&got)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "standard" {
		t.Fatalf("complexity=%q", got)
	}
}

func TestSetLastStallSignatureUpdatesAgent(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "flaky task", Gear: 2, RiskTier: "green", Source: "dashboard"})
	agentID, err := s.RegisterAgent(taskID, "sid-1", "impl-1", "implementer")
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SetLastStallSignature(agentID, "repeated_error"); err != nil {
		t.Fatal(err)
	}

	var sig string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT IFNULL(last_stall_signature,'') FROM agents WHERE id=?`, agentID).Scan(&sig)
	})
	if err != nil {
		t.Fatal(err)
	}
	if sig != "repeated_error" {
		t.Fatalf("last_stall_signature=%q, want repeated_error", sig)
	}
}

func TestSetLastStallSignatureRejectsUnknownAgent(t *testing.T) {
	s, _ := newStoreWithProject(t)
	if err := s.SetLastStallSignature(9999, "loop"); !errors.Is(err, ErrAgentNotFound) {
		t.Fatalf("err=%v, want ErrAgentNotFound", err)
	}
}
