package master

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/llm"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// runLLM is indirected so tests never invoke the real claude binary.
var runLLM = llm.Run

// SetLLMRunnerForTesting overrides the LLM call for tests OUTSIDE this
// package (internal/daemon's supervisor tests, which exercise Decompose
// indirectly through Requeue). Production code never calls this.
func SetLLMRunnerForTesting(fn func(prompt string, opts llm.RunOpts) (string, error)) (restore func()) {
	orig := runLLM
	runLLM = fn
	return func() { runLLM = orig }
}

type decomposeResponse struct {
	ExpectedOutput string `json:"expected_output"`
	Complexity     string `json:"complexity"` // "simple" | "standard" | "heavy" | "fable"
}

// complexityModel maps Master's complexity judgment to a model alias for
// dispatch. "fable" is deliberately not mapped here -- callers must force
// risk_tier to red and pause instead of dispatching it.
var complexityModel = map[string]string{
	"simple":   "haiku",
	"standard": "sonnet",
	"heavy":    "opus",
}

// safeComplexity is the allow-list of complexity values that are safe to
// leave un-gated. Anything else -- the explicit "fable" value OR any
// unrecognized/malformed value -- must trigger the red-tier force. Fail
// closed, not open, since an LLM (especially haiku, the cheapest/least-
// steerable model this call uses) can emit off-spec output.
var safeComplexity = map[string]bool{
	"simple":   true,
	"standard": true,
	"heavy":    true,
}

// Decompose is the "CTO thinks about what to assign" step.
// store.SuggestGearRisk already ran deterministically at task creation --
// Decompose does NOT re-decide gear/risk from scratch; it only writes what a
// lookup can't: the review contract and the complexity tier. If Master's
// complexity judgment is "fable", the task's risk_tier is force-set to red
// -- Fable may be *proposed*, never silently dispatched.
func Decompose(s *store.Store, taskID int64) error {
	tripped, err := s.MasterBreakerTripped()
	if err != nil {
		return fmt.Errorf("master.Decompose: MasterBreakerTripped: %w", err)
	}
	if tripped {
		return store.ErrMasterUnavailable
	}

	var title, body string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT title, IFNULL(body,'') FROM tasks WHERE id=?`, taskID).Scan(&title, &body)
	})
	if err != nil {
		return fmt.Errorf("master.Decompose: load task %d: %w", taskID, err)
	}

	prompt := fmt.Sprintf(
		`Task title: %s
Task body: %s

Reply with ONLY a JSON object of the shape {"expected_output": string, "complexity": "simple"|"standard"|"heavy"|"fable"}.
expected_output is the concrete, checkable contract a reviewer will diff the result against.
complexity is your judgment of how much reasoning this task needs -- pick "fable" only if this genuinely needs a frontier judgment call beyond opus, not by default.`,
		title, body)

	raw, err := runLLM(prompt, llm.RunOpts{Model: "haiku"})
	if err != nil {
		recordMasterFailure(s, taskID, "decompose", title, "error")
		return fmt.Errorf("master.Decompose: llm.Run: %w", err)
	}

	var resp decomposeResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		recordMasterFailure(s, taskID, "decompose", title, "malformed")
		return fmt.Errorf("master.Decompose: decode LLM response: %w (raw: %s)", err, raw)
	}

	needsRedTier := !safeComplexity[resp.Complexity]

	err = s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET expected_output=? WHERE id=?`, resp.ExpectedOutput, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return store.ErrTaskNotFound
		}
		if needsRedTier {
			if _, err := tx.Exec(`UPDATE tasks SET risk_tier='red' WHERE id=?`, taskID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("master.Decompose: write task %d: %w", taskID, err)
	}

	if err := logDecision(s, taskID, "decompose", title, resp.ExpectedOutput, complexityModel[resp.Complexity], "ok"); err != nil {
		return fmt.Errorf("master.Decompose: logDecision: %w", err)
	}
	return nil
}

// recordMasterFailure logs the failed attempt (outcome != "ok") AND bumps
// Master's own circuit breaker. Logging/bump errors are swallowed but
// printed -- the ORIGINAL llm/decode error is always what the caller sees
// and returns; silently losing the breaker bump would let a broken Master
// run unbounded, which is the one failure mode this whole mechanism exists
// to prevent.
func recordMasterFailure(s *store.Store, taskID int64, kind, input, outcome string) {
	if err := logDecision(s, taskID, kind, input, "", "", outcome); err != nil {
		log.Printf("master: failed to log %s outcome for task %d: %v", outcome, taskID, err)
	}
	if _, err := s.BumpMasterBreaker(outcome); err != nil {
		log.Printf("master: failed to bump breaker after %s outcome: %v", outcome, err)
	}
}

type reviewResponse struct {
	Pass   bool   `json:"pass"`
	Reason string `json:"reason"`
}

// Review is the "agent completes, sent to master for review" step.
// Mechanical checks run first and need no LLM call at all: if tests_passed
// is explicitly set (0 or 1, not NULL), that alone decides it. LLM judgment
// only runs when there's an expected_output contract AND the mechanical
// signal didn't already decide.
//
// Review drives the EXISTING lifecycle machinery rather than setting
// tasks.status itself: store.Verdict is documented as the only place that
// sets done/rework, so pass and under-cap-fail both go through it. Only the
// at-cap escalation sets 'blocked' directly (guarded on status='in_review',
// matching the existing precedent in questions_api.go's handleCreateQuestion,
// which already sets 'blocked' from outside Verdict for a different reason
// -- Verdict's "only place" guarantee is scoped to done/rework, not blocked).
func Review(s *store.Store, taskID int64) (pass bool, err error) {
	tripped, err := s.MasterBreakerTripped()
	if err != nil {
		return false, fmt.Errorf("master.Review: MasterBreakerTripped: %w", err)
	}
	if tripped {
		return false, store.ErrMasterUnavailable
	}

	var testsPassed sql.NullBool
	var expectedOutput string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT tests_passed, IFNULL(expected_output,'') FROM tasks WHERE id=?`, taskID).
			Scan(&testsPassed, &expectedOutput)
	})
	if err != nil {
		return false, fmt.Errorf("master.Review: load task %d: %w", taskID, err)
	}

	var reason string
	switch {
	case testsPassed.Valid:
		pass = testsPassed.Bool
		reason = "mechanical: tests_passed"
	case expectedOutput != "":
		pass, reason, err = judgeAgainstContract(s, taskID, expectedOutput)
		if err != nil {
			return false, err
		}
	default:
		// No contract and no mechanical signal: fall back to today's manual
		// review behavior untouched -- Review has nothing to decide.
		return false, fmt.Errorf("master.Review: task %d has no expected_output and no tests_passed signal; falls back to manual review", taskID)
	}

	if pass {
		if err := s.Verdict(taskID, "pass", reason, "master"); err != nil {
			return false, fmt.Errorf("master.Review: Verdict(pass): %w", err)
		}
		return true, logDecision(s, taskID, "accept", expectedOutput, reason, "", "ok")
	}

	round, err := s.BumpReviewRound(taskID)
	if err != nil {
		return false, fmt.Errorf("master.Review: BumpReviewRound: %w", err)
	}
	if round >= store.ReviewRoundCap {
		if err := blockTask(s, taskID); err != nil {
			return false, err
		}
		return false, logDecision(s, taskID, "escalate", expectedOutput, reason, "", "ok")
	}
	if err := s.Verdict(taskID, "fail", reason, "master"); err != nil {
		return false, fmt.Errorf("master.Review: Verdict(fail): %w", err)
	}
	return false, logDecision(s, taskID, "reject", expectedOutput, reason, "", "ok")
}

// Brief is MasterBrief() from the addendum spec §5.1: a third, stateless
// entry point alongside Decompose/Review. It reads master_log rows from the
// last 24h and summarizes them into a short "since you've been away"
// briefing, cached once per calendar day via SaveBriefing's INSERT OR
// IGNORE. Callers should call this cheaply and often (Task 6's daily
// ticker) -- the existence check happens FIRST and is nearly free; the LLM
// call only runs on a genuine cache miss.
//
// Unlike Decompose/Review, a failed LLM call here is NOT logged to
// master_log via recordMasterFailure: master_log.task_id is NOT NULL
// (migration 006), and Brief has no task to attribute the attempt to. The
// breaker is still bumped directly so a broken Master trips the same
// global breaker Decompose/Review observe, just without a phantom
// master_log row.
func Brief(s *store.Store) error {
	if _, _, ok, err := s.TodayBriefing(); err != nil {
		return fmt.Errorf("master.Brief: TodayBriefing: %w", err)
	} else if ok {
		return nil
	}

	tripped, err := s.MasterBreakerTripped()
	if err != nil {
		return fmt.Errorf("master.Brief: MasterBreakerTripped: %w", err)
	}
	if tripped {
		return store.ErrMasterUnavailable
	}

	summary, err := s.RecentMasterLogSummary(24 * 60 * 60)
	if err != nil {
		return fmt.Errorf("master.Brief: RecentMasterLogSummary: %w", err)
	}

	prompt := fmt.Sprintf(
		`Here is the last 24h of task activity:
%s

Write a short (2-3 sentence), plain-language "since you've been away" summary for the owner. Mention what got done, anything blocked or escalated, and anything that needs their attention. No preamble, no markdown, just the sentences.`,
		summary)

	text, err := runLLM(prompt, llm.RunOpts{Model: "haiku"})
	if err != nil {
		if _, bumpErr := s.BumpMasterBreaker("error"); bumpErr != nil {
			log.Printf("master.Brief: failed to bump breaker: %v", bumpErr)
		}
		return fmt.Errorf("master.Brief: llm.Run: %w", err)
	}

	return s.SaveBriefing(time.Now().Format("2006-01-02"), text)
}

func judgeAgainstContract(s *store.Store, taskID int64, expectedOutput string) (pass bool, reason string, err error) {
	prompt := fmt.Sprintf(
		`Expected output contract: %s

Reply with ONLY a JSON object of the shape {"pass": bool, "reason": string} judging whether the completed work satisfies the contract.`,
		expectedOutput)
	raw, err := runLLM(prompt, llm.RunOpts{Model: "haiku"})
	if err != nil {
		// "review_error", not "reject": decision_kind='reject' means a
		// review actually RAN and was judged fail (always paired with
		// s.Verdict(taskID, "fail", ...) and BumpReviewRound below) --
		// neither of those happens here, since the review attempt itself
		// never ran to completion. Logging "reject" would be a phantom
		// rejection with no matching verdict/round bump.
		recordMasterFailure(s, taskID, "review_error", expectedOutput, "error")
		return false, "", fmt.Errorf("master.Review: llm.Run: %w", err)
	}
	var resp reviewResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		recordMasterFailure(s, taskID, "review_error", expectedOutput, "malformed")
		return false, "", fmt.Errorf("master.Review: decode LLM response: %w (raw: %s)", err, raw)
	}
	return resp.Pass, resp.Reason, nil
}

// blockTask escalates a review-exhausted task, guarded to only fire from
// in_review -- same precondition Verdict enforces for done/rework, kept
// consistent here even though this path bypasses Verdict itself.
func blockTask(s *store.Store, taskID int64) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET status='blocked' WHERE id=? AND status='in_review'`, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return store.ErrInvalidTransition
		}
		return nil
	})
}

func logDecision(s *store.Store, taskID int64, kind, input, output, model, outcome string) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO master_log(task_id, decision_kind, input_summary, output_summary, model_used, outcome)
			VALUES(?,?,?,?,?,?)`, taskID, kind, truncate(input, 2048), truncate(output, 2048), model, outcome)
		return err
	})
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
