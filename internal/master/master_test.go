package master

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/llm"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func newStoreWithProject(t *testing.T) (*store.Store, int64) {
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
	return s, 1
}

func fakeLLM(t *testing.T, respond func(prompt string) string) func() {
	t.Helper()
	orig := runLLM
	runLLM = func(prompt string, opts llm.RunOpts) (string, error) {
		return respond(prompt), nil
	}
	return func() { runLLM = orig }
}

func TestDecomposeWritesContractAndComplexity(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, err := s.CreateTask(store.NewTask{ProjectID: p, Title: "add invoice tax field", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}

	restore := fakeLLM(t, func(prompt string) string {
		out, _ := json.Marshal(decomposeResponse{
			ExpectedOutput: "invoice.tax_amount computed and persisted",
			Complexity:     "standard",
		})
		return string(out)
	})
	defer restore()

	if err := Decompose(s, taskID); err != nil {
		t.Fatal(err)
	}

	var expectedOutput string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT expected_output FROM tasks WHERE id=?`, taskID).Scan(&expectedOutput)
	})
	if err != nil {
		t.Fatal(err)
	}
	if expectedOutput != "invoice.tax_amount computed and persisted" {
		t.Fatalf("expected_output=%q", expectedOutput)
	}

	var kind, modelUsed string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT decision_kind, model_used FROM master_log WHERE task_id=?`, taskID).Scan(&kind, &modelUsed)
	})
	if err != nil {
		t.Fatal(err)
	}
	if kind != "decompose" {
		t.Fatalf("decision_kind=%q, want decompose", kind)
	}
}

func TestDecomposeForcesRedTierWhenComplexityIsHeavyFable(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "rewrite the whole billing engine", Gear: 2, RiskTier: "green", Source: "dashboard"})

	restore := fakeLLM(t, func(prompt string) string {
		out, _ := json.Marshal(decomposeResponse{
			ExpectedOutput: "billing engine rewritten",
			Complexity:     "fable", // Master proposing Fable-tier judgment
		})
		return string(out)
	})
	defer restore()

	if err := Decompose(s, taskID); err != nil {
		t.Fatal(err)
	}

	var riskTier string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT risk_tier FROM tasks WHERE id=?`, taskID).Scan(&riskTier)
	})
	if err != nil {
		t.Fatal(err)
	}
	if riskTier != "red" {
		t.Fatalf("risk_tier=%q, want red when complexity=fable (spec decision #4)", riskTier)
	}
}

func TestDecomposeDoesNotForceRedTierForHeavy(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "refactor the payment reconciliation job", Gear: 2, RiskTier: "green", Source: "dashboard"})

	restore := fakeLLM(t, func(prompt string) string {
		out, _ := json.Marshal(decomposeResponse{
			ExpectedOutput: "reconciliation job refactored, same output for existing test fixtures",
			Complexity:     "heavy",
		})
		return string(out)
	})
	defer restore()

	if err := Decompose(s, taskID); err != nil {
		t.Fatal(err)
	}

	var riskTier string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT risk_tier FROM tasks WHERE id=?`, taskID).Scan(&riskTier)
	})
	if err != nil {
		t.Fatal(err)
	}
	if riskTier != "green" {
		t.Fatalf("risk_tier=%q, want green (heavy must NOT trip the fable gate)", riskTier)
	}
}

func TestDecomposeForcesRedTierForUnrecognizedComplexity(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "something ambiguous", Gear: 2, RiskTier: "green", Source: "dashboard"})

	restore := fakeLLM(t, func(prompt string) string {
		// Simulates an off-spec LLM response -- not one of the 4 documented values.
		out, _ := json.Marshal(decomposeResponse{
			ExpectedOutput: "unclear",
			Complexity:     "extreme",
		})
		return string(out)
	})
	defer restore()

	if err := Decompose(s, taskID); err != nil {
		t.Fatal(err)
	}

	var riskTier string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT risk_tier FROM tasks WHERE id=?`, taskID).Scan(&riskTier)
	})
	if err != nil {
		t.Fatal(err)
	}
	if riskTier != "red" {
		t.Fatalf("risk_tier=%q, want red (unrecognized complexity must fail closed)", riskTier)
	}
}

func TestReviewPassesOnMechanicalTestsPassed(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "fix off-by-one in pagination", Gear: 1, RiskTier: "green", Source: "dashboard"})
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_review', tests_passed=1 WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// No LLM call should happen for a mechanical pass -- fail the test if it does.
	restore := fakeLLM(t, func(prompt string) string {
		t.Fatal("Review should not call the LLM when tests_passed=1 mechanically decides it")
		return ""
	})
	defer restore()

	pass, err := Review(s, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if !pass {
		t.Fatal("expected pass=true")
	}

	var status string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "done" {
		t.Fatalf("status=%q, want done -- Review must drive Verdict, not just report pass=true", status)
	}
}

func TestReviewRejectsUnderCapGoesToRework(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "reconcile ledger totals", Gear: 2, RiskTier: "green", Source: "dashboard"})
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_review', expected_output='ledger totals reconcile to the penny' WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	restore := fakeLLM(t, func(prompt string) string {
		out, _ := json.Marshal(reviewResponse{Pass: false, Reason: "totals still off by rounding"})
		return string(out)
	})
	defer restore()

	pass, err := Review(s, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if pass {
		t.Fatal("expected pass=false")
	}

	var status string
	var round int
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, review_round FROM tasks WHERE id=?`, taskID).Scan(&status, &round)
	})
	if err != nil {
		t.Fatal(err)
	}
	if round != 1 {
		t.Fatalf("review_round=%d, want 1", round)
	}
	if status != "rework" {
		t.Fatalf("status=%q, want rework (under the cap, driven through Verdict)", status)
	}
}

func TestReviewEscalatesAtRoundCap(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "reconcile ledger totals", Gear: 2, RiskTier: "green", Source: "dashboard"})
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_review', expected_output='ledger totals reconcile to the penny', review_round=? WHERE id=?`,
			store.ReviewRoundCap-1, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	restore := fakeLLM(t, func(prompt string) string {
		out, _ := json.Marshal(reviewResponse{Pass: false, Reason: "totals still off by rounding"})
		return string(out)
	})
	defer restore()

	pass, err := Review(s, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if pass {
		t.Fatal("expected pass=false")
	}

	var status string
	var round int
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, review_round FROM tasks WHERE id=?`, taskID).Scan(&status, &round)
	})
	if err != nil {
		t.Fatal(err)
	}
	if round != store.ReviewRoundCap {
		t.Fatalf("review_round=%d, want %d", round, store.ReviewRoundCap)
	}
	if status != "blocked" {
		t.Fatalf("status=%q, want blocked at the round cap", status)
	}
}

func TestReviewFailsOnMechanicalTestsFailed(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "fix off-by-one in pagination", Gear: 1, RiskTier: "green", Source: "dashboard"})
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_review', tests_passed=0 WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// No LLM call should happen -- tests_passed=0 mechanically decides it, same as tests_passed=1.
	restore := fakeLLM(t, func(prompt string) string {
		t.Fatal("Review should not call the LLM when tests_passed=0 mechanically decides it")
		return ""
	})
	defer restore()

	pass, err := Review(s, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if pass {
		t.Fatal("expected pass=false")
	}

	var status string
	var round int
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, review_round FROM tasks WHERE id=?`, taskID).Scan(&status, &round)
	})
	if err != nil {
		t.Fatal(err)
	}
	if round != 1 {
		t.Fatalf("review_round=%d, want 1", round)
	}
	if status != "rework" {
		t.Fatalf("status=%q, want rework (mechanical fail, under the round cap, driven through Verdict)", status)
	}
}

func TestDecomposeRefusesWhenBreakerTripped(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "add invoice tax field", Gear: 2, RiskTier: "green", Source: "dashboard"})

	for i := 0; i < store.MasterBreakerTripThreshold; i++ {
		if _, err := s.BumpMasterBreaker("error"); err != nil {
			t.Fatal(err)
		}
	}

	restore := fakeLLM(t, func(prompt string) string {
		t.Fatal("Decompose must not call the LLM once the breaker is tripped")
		return ""
	})
	defer restore()

	err := Decompose(s, taskID)
	if !errors.Is(err, store.ErrMasterUnavailable) {
		t.Fatalf("err=%v, want store.ErrMasterUnavailable", err)
	}
}

func TestDecomposeBumpsBreakerOnMalformedResponse(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "add invoice tax field", Gear: 2, RiskTier: "green", Source: "dashboard"})

	restore := fakeLLM(t, func(prompt string) string { return "not json" })
	defer restore()

	if err := Decompose(s, taskID); err == nil {
		t.Fatal("expected a decode error")
	}

	var outcome string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT outcome FROM master_log WHERE task_id=?`, taskID).Scan(&outcome)
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome != "malformed" {
		t.Fatalf("outcome=%q, want malformed", outcome)
	}

	tripped, err := s.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if tripped {
		t.Fatal("one malformed outcome alone must not trip the breaker (threshold is 3)")
	}
}

// TestReviewLogsReviewErrorNotPhantomRejectionOnMalformedResponse guards
// against recordMasterFailure logging decision_kind='reject' for a review
// attempt that never actually ran to completion. 'reject' is documented (and
// used elsewhere in this file) to mean "the reviewed work was judged and
// rejected", always paired with Verdict(fail) + BumpReviewRound -- neither
// of which happens when the LLM call itself fails to decode. A failed
// attempt must be logged as 'review_error' instead, and must not silently
// drive a phantom rejection through the task's real state.
func TestReviewLogsReviewErrorNotPhantomRejectionOnMalformedResponse(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "reconcile ledger totals", Gear: 2, RiskTier: "green", Source: "dashboard"})
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='in_review', expected_output='ledger totals reconcile to the penny' WHERE id=?`, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	restore := fakeLLM(t, func(prompt string) string { return "not json" })
	defer restore()

	if _, err := Review(s, taskID); err == nil {
		t.Fatal("expected a decode error")
	}

	var kind, outcome string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT decision_kind, outcome FROM master_log WHERE task_id=?`, taskID).Scan(&kind, &outcome)
	})
	if err != nil {
		t.Fatal(err)
	}
	if kind != "review_error" {
		t.Fatalf("decision_kind=%q, want review_error -- 'reject' means a review actually ran and was judged fail, which never happened here", kind)
	}
	if outcome != "malformed" {
		t.Fatalf("outcome=%q, want malformed", outcome)
	}

	var status string
	var round int
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, review_round FROM tasks WHERE id=?`, taskID).Scan(&status, &round)
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "in_review" {
		t.Fatalf("status=%q, want in_review unchanged -- a failed review attempt must not silently drive a phantom rejection through Verdict", status)
	}
	if round != 0 {
		t.Fatalf("review_round=%d, want 0 unchanged -- BumpReviewRound must not fire on a review attempt that never ran", round)
	}
}

func TestReviewAtCapFailsClosedWhenStatusAlreadyChanged(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "reconcile ledger totals", Gear: 2, RiskTier: "green", Source: "dashboard"})
	// Simulate the task having already been requeued out from under Review
	// (e.g. by a concurrent RequeueForRevival) before blockTask runs --
	// status is 'unclaimed', NOT 'in_review', even though review_round is
	// already at the cap.
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='unclaimed', expected_output='ledger totals reconcile to the penny', review_round=? WHERE id=?`,
			store.ReviewRoundCap-1, taskID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	restore := fakeLLM(t, func(prompt string) string {
		out, _ := json.Marshal(reviewResponse{Pass: false, Reason: "totals still off by rounding"})
		return string(out)
	})
	defer restore()

	_, err = Review(s, taskID)
	if !errors.Is(err, store.ErrInvalidTransition) {
		t.Fatalf("err=%v, want store.ErrInvalidTransition -- blockTask's guard failure must not be silently swallowed", err)
	}
}

func TestBriefGeneratesFromMasterLogAndSaves(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, _ := s.CreateTask(store.NewTask{ProjectID: p, Title: "add invoice tax field", Gear: 2, RiskTier: "green", Source: "dashboard"})

	restore := fakeLLM(t, func(prompt string) string { return "2 tasks moved to done, no escalations." })
	defer restore()

	if err := Brief(s); err != nil {
		t.Fatal(err)
	}

	text, _, ok, err := s.TodayBriefing()
	if err != nil {
		t.Fatal(err)
	}
	if !ok || text != "2 tasks moved to done, no escalations." {
		t.Fatalf("text=%q ok=%v", text, ok)
	}
	_ = taskID
}

func TestBriefIsNoOpWhenAlreadyGeneratedToday(t *testing.T) {
	s, _ := newStoreWithProject(t)
	if err := s.SaveBriefing(time.Now().Format("2006-01-02"), "already have one"); err != nil {
		t.Fatal(err)
	}

	restore := fakeLLM(t, func(prompt string) string {
		t.Fatal("Brief must not call the LLM when today's briefing already exists")
		return ""
	})
	defer restore()

	if err := Brief(s); err != nil {
		t.Fatal(err)
	}
}

func TestBriefRefusesWhenBreakerTripped(t *testing.T) {
	s, _ := newStoreWithProject(t)
	for i := 0; i < store.MasterBreakerTripThreshold; i++ {
		if _, err := s.BumpMasterBreaker("error"); err != nil {
			t.Fatal(err)
		}
	}

	restore := fakeLLM(t, func(prompt string) string {
		t.Fatal("Brief must not call the LLM once the breaker is tripped")
		return ""
	})
	defer restore()

	err := Brief(s)
	if !errors.Is(err, store.ErrMasterUnavailable) {
		t.Fatalf("err=%v, want store.ErrMasterUnavailable", err)
	}
}
