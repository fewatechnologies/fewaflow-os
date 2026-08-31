package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newStoreWithProject(t *testing.T) (*Store, int64) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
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
	return s, 1
}

func TestParseGearOverride(t *testing.T) {
	clean, g := ParseGearOverride("fix the footer typo [gear:1]")
	if g != 1 || clean != "fix the footer typo" {
		t.Fatalf("got clean=%q gear=%d", clean, g)
	}
	if _, g := ParseGearOverride("no override here"); g != 0 {
		t.Fatalf("expected no override, got %d", g)
	}
}

func TestSuggestGearRisk(t *testing.T) {
	if g, r := SuggestGearRisk("add a subscription billing migration"); g != 2 || r != "red" {
		t.Fatalf("migration must be gear2/red, got %d/%s", g, r)
	}
	// prefix-match: the exact live-caught case ("migration", not "migrat")
	if _, r := SuggestGearRisk("Add subscription proration migration"); r != "red" {
		t.Fatalf("'migration' must be red, got %s", r)
	}
	if _, r := SuggestGearRisk("seed the demo store data"); r != "red" {
		t.Fatalf("'seed' must be red, got %s", r)
	}
	if g, r := SuggestGearRisk("fix typo in the footer label"); g != 1 || r != "green" {
		t.Fatalf("typo must be gear1/green, got %d/%s", g, r)
	}
	if g, r := SuggestGearRisk("add service radius filter to directory"); g != 2 || r != "green" {
		t.Fatalf("normal feature must be gear2/green, got %d/%s", g, r)
	}
}

func TestCreateAndCountUnclaimed(t *testing.T) {
	s, p := newStoreWithProject(t)
	if _, err := s.CreateTask(NewTask{ProjectID: p, Title: "a", Gear: 2, RiskTier: "green", Source: "dashboard"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(NewTask{ProjectID: p, Title: "b", Gear: 1, RiskTier: "green", Source: "inbox.md"}); err != nil {
		t.Fatal(err)
	}
	n, err := s.CountUnclaimed(p)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("unclaimed = %d, want 2", n)
	}
}

// Exactly one of N sessions claims the single available task.
func TestClaimNextIsAtomic(t *testing.T) {
	s, p := newStoreWithProject(t)
	if _, err := s.CreateTask(NewTask{ProjectID: p, Title: "only", Gear: 2, RiskTier: "green", Source: "dashboard"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	got := make(chan int64, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id, err := s.ClaimNext(string(rune('a'+n)), p)
			if err == nil && id != 0 {
				got <- id
			}
		}(i)
	}
	wg.Wait()
	close(got)
	if len(got) != 1 {
		t.Fatalf("claimers = %d, want exactly 1", len(got))
	}
	// and nothing unclaimed remains
	if n, _ := s.CountUnclaimed(p); n != 0 {
		t.Fatalf("unclaimed after claim = %d, want 0", n)
	}
}

func TestClaimNextEmptyReturnsZero(t *testing.T) {
	s, p := newStoreWithProject(t)
	id, err := s.ClaimNext("s1", p)
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Fatalf("claim on empty project = %d, want 0", id)
	}
}

func TestSubmitReviewFromInProgress(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	mustSetStatus(t, s, taskID, "in_progress")

	if err := s.SubmitReview(taskID, true); err != nil {
		t.Fatal(err)
	}
	status, testsPassed := taskStatusAndTests(t, s, taskID)
	if status != "in_review" {
		t.Fatalf("status = %q, want in_review", status)
	}
	if !testsPassed.Valid || testsPassed.Int64 != 1 {
		t.Fatalf("tests_passed = %+v, want true", testsPassed)
	}
}

func TestSubmitReviewFromReworkLoopsBack(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	mustSetStatus(t, s, taskID, "rework")

	if err := s.SubmitReview(taskID, true); err != nil {
		t.Fatal(err)
	}
	status, _ := taskStatusAndTests(t, s, taskID)
	if status != "in_review" {
		t.Fatalf("status = %q, want in_review", status)
	}
}

func TestSubmitReviewRejectsWrongState(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	// still 'unclaimed' — submit-review is not valid from here
	if err := s.SubmitReview(taskID, true); err != ErrInvalidTransition {
		t.Fatalf("err = %v, want ErrInvalidTransition", err)
	}
}

func TestVerdictPassMovesToDone(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	mustSetStatus(t, s, taskID, "in_review")

	if err := s.Verdict(taskID, "pass", "", "owner"); err != nil {
		t.Fatal(err)
	}
	status, _ := taskStatusAndTests(t, s, taskID)
	if status != "done" {
		t.Fatalf("status = %q, want done", status)
	}
}

func TestVerdictFailMovesToReworkWithReason(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	mustSetStatus(t, s, taskID, "in_review")

	if err := s.Verdict(taskID, "fail", "missing error handling", "owner"); err != nil {
		t.Fatal(err)
	}
	status, body := taskStatusAndBody(t, s, taskID)
	if status != "rework" {
		t.Fatalf("status = %q, want rework", status)
	}
	if body != "missing error handling" {
		t.Fatalf("body = %q, want the feedback reason", body)
	}
}

func TestVerdictRejectsWrongState(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "impl", Gear: 2, RiskTier: "green", Source: "dashboard"})
	// still 'unclaimed' — verdict is not valid from here
	if err := s.Verdict(taskID, "pass", "", "owner"); err != ErrInvalidTransition {
		t.Fatalf("err = %v, want ErrInvalidTransition", err)
	}
}

func TestRecordAgentFinalMovesTaskToReviewWithExactResponse(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "impl", Gear: 2, RiskTier: "green", Source: "chat:sid-1"})
	if err := s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE tasks SET status='in_progress',owner_sid='sid-1' WHERE id=?`, taskID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agents(task_id,sid,role,state) VALUES(?,'sid-1','primary','running')`, taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := "Fixed and checked.\n\n- First result\n- Second result"
	if err := s.RecordAgentFinal(taskID, "sid-1", response); err != nil {
		t.Fatal(err)
	}
	var status, body, agentState, result string
	if err := s.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT status,body FROM tasks WHERE id=?`, taskID).Scan(&status, &body); err != nil {
			return err
		}
		return db.QueryRow(`SELECT state,result FROM agents WHERE task_id=?`, taskID).Scan(&agentState, &result)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "in_review" || body != response || agentState != "ended" || result != response {
		t.Fatalf("status=%q body=%q agent=%q result=%q", status, body, agentState, result)
	}
}

func TestClearDoneTaskIsRecoverable(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "finished", Gear: 2, RiskTier: "green", Source: "dashboard"})
	mustSetStatus(t, s, taskID, "done")
	if err := s.ClearDoneTask(taskID); err != nil {
		t.Fatal(err)
	}
	status, _ := taskStatusAndTests(t, s, taskID)
	if status != "cleared" {
		t.Fatalf("status=%q, want cleared", status)
	}
	if err := s.RestoreArchivedTask(taskID); err != nil {
		t.Fatal(err)
	}
	status, _ = taskStatusAndTests(t, s, taskID)
	if status != "done" {
		t.Fatalf("restored status=%q, want done", status)
	}
}

// TestFullLifecycleLoop walks a task through the exact loop the spec
// requires: in_progress -> in_review -> rework -> in_review -> done, with a
// fresh agent registered per attempt (the rework re-dispatch).
func TestFullLifecycleLoop(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "billing fix", Gear: 2, RiskTier: "green", Source: "dashboard"})
	mustSetStatus(t, s, taskID, "in_progress")

	if _, err := s.RegisterAgent(taskID, "sid-1", "implementer-attempt-1", "implementer"); err != nil {
		t.Fatal(err)
	}
	if err := s.SubmitReview(taskID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Verdict(taskID, "fail", "edge case not handled", "owner"); err != nil {
		t.Fatal(err)
	}
	status, _ := taskStatusAndTests(t, s, taskID)
	if status != "rework" {
		t.Fatalf("after first fail, status = %q, want rework", status)
	}

	if _, err := s.RegisterAgent(taskID, "sid-2", "implementer-attempt-2", "implementer"); err != nil {
		t.Fatal(err)
	}
	if err := s.SubmitReview(taskID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Verdict(taskID, "pass", "", "owner"); err != nil {
		t.Fatal(err)
	}
	status, _ = taskStatusAndTests(t, s, taskID)
	if status != "done" {
		t.Fatalf("final status = %q, want done", status)
	}

	var agentCount int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM agents WHERE task_id=?`, taskID).Scan(&agentCount)
	})
	if err != nil {
		t.Fatal(err)
	}
	if agentCount != 2 {
		t.Fatalf("agents across both attempts = %d, want 2", agentCount)
	}
}

func TestSetExpectedOutputAndBumpReviewRound(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, err := s.CreateTask(NewTask{ProjectID: p, Title: "add invoice tax field", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SetExpectedOutput(taskID, "invoice.tax_amount computed and persisted; existing invoices unaffected"); err != nil {
		t.Fatal(err)
	}

	var got string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT expected_output FROM tasks WHERE id=?`, taskID).Scan(&got)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "invoice.tax_amount computed and persisted; existing invoices unaffected" {
		t.Fatalf("expected_output=%q", got)
	}

	for i := 1; i <= 3; i++ {
		round, err := s.BumpReviewRound(taskID)
		if err != nil {
			t.Fatal(err)
		}
		if round != i {
			t.Fatalf("round=%d, want %d", round, i)
		}
	}

	if err := s.SetExpectedOutput(999999, "text"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("SetExpectedOutput on missing task: got %v, want ErrTaskNotFound", err)
	}
}

func TestRequeueForRevival(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(NewTask{ProjectID: p, Title: "flaky migration", Gear: 2, RiskTier: "green", Source: "dashboard"})
	// simulate a claimed, in-progress task
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_progress', owner_sid='sid-1', claim_seq=1 WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.RequeueForRevival(taskID, "prior attempt got as far as: migrated 3 of 5 tenants"); err != nil {
		t.Fatal(err)
	}

	var status, ownerSid, body string
	var claimSeq int
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, IFNULL(owner_sid,''), claim_seq, IFNULL(body,'') FROM tasks WHERE id=?`, taskID).
			Scan(&status, &ownerSid, &claimSeq, &body)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "unclaimed" || ownerSid != "" || claimSeq != 2 {
		t.Fatalf("status=%q owner=%q claim_seq=%d, want unclaimed/''/2", status, ownerSid, claimSeq)
	}
	if !strings.Contains(body, "prior attempt got as far as") {
		t.Fatalf("body=%q, want it to contain the enriched context", body)
	}
}

func mustSetStatus(t *testing.T, s *Store, taskID int64, status string) {
	t.Helper()
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status=? WHERE id=?`, status, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func taskStatusAndTests(t *testing.T, s *Store, taskID int64) (string, sql.NullInt64) {
	t.Helper()
	var status string
	var testsPassed sql.NullInt64
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, tests_passed FROM tasks WHERE id=?`, taskID).Scan(&status, &testsPassed)
	})
	if err != nil {
		t.Fatal(err)
	}
	return status, testsPassed
}

func taskStatusAndBody(t *testing.T, s *Store, taskID int64) (string, string) {
	t.Helper()
	var status, body string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, COALESCE(body,'') FROM tasks WHERE id=?`, taskID).Scan(&status, &body)
	})
	if err != nil {
		t.Fatal(err)
	}
	return status, body
}
