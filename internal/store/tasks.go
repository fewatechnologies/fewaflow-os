package store

import (
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// NewTask is a request to create a task. Gear/RiskTier are precomputed by the
// caller (the daemon) at creation time so /fw-start is a lookup, never an LLM
// deliberation.
type NewTask struct {
	ProjectID int64
	Title     string
	Gear      int
	RiskTier  string // "green" | "red"
	Source    string // "inbox.md" | "dashboard" | "chat:<sid>"
}

var gearTag = regexp.MustCompile(`\[gear:([123])\]`)

// ParseGearOverride pulls a `[gear:N]` tag out of a title and returns the
// cleaned title plus the override (0 if none).
func ParseGearOverride(title string) (string, int) {
	m := gearTag.FindStringSubmatch(title)
	if m == nil {
		return strings.TrimSpace(title), 0
	}
	g, _ := strconv.Atoi(m[1])
	clean := strings.TrimSpace(gearTag.ReplaceAllString(title, ""))
	return clean, g
}

// redWords flags a title that likely touches an irreversible surface, so it is
// created RED (and never auto-selected into Gear 1). This is a coarse
// creation-time signal; the real RED decision is made from the actual diff at
// deploy time (guard-deploy). Over-inclusion is the safe direction (spec §8.2).
// Prefix match (no trailing \b) so "migration"/"migrations"/"seeder"/"deployment"
// all trip — a trailing \b would fail on "migration" (no boundary after "migrat").
var redWords = regexp.MustCompile(`(?i)\b(migrat|schema|seed|auth|permission|policy|billing|payment|invoic|deploy|drop table|truncate|password|token|secret)`)

// SuggestGearRisk is the deterministic creation-time heuristic. A short,
// single-verb title with no RED words is Gear 1 (direct); anything touching a
// RED surface is Gear 2 + red; everything else defaults to Gear 2 green.
func SuggestGearRisk(title string) (gear int, risk string) {
	risk = "green"
	if redWords.MatchString(title) {
		return 2, "red"
	}
	// trivial-looking: few words, mentions typo/copy/text/label/rename
	trivial := regexp.MustCompile(`(?i)\b(typo|wording|copy|label|text|rename|spelling|punctuation)\b`)
	if trivial.MatchString(title) && len(strings.Fields(title)) <= 12 {
		return 1, "green"
	}
	return 2, "green"
}

// CreateTask inserts an unclaimed task and returns its id.
func (s *Store) CreateTask(t NewTask) (int64, error) {
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`
			INSERT INTO tasks(project_id, title, gear, risk_tier, status, source)
			VALUES(?,?,?,?,'unclaimed',?)`,
			t.ProjectID, t.Title, t.Gear, t.RiskTier, t.Source)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// ClaimNext atomically claims the oldest unclaimed task in a project for a
// session, returning its id (0 if none). The UPDATE ... WHERE owner_sid IS NULL
// is the atomic claim proven in store_test.go: exactly one racer wins.
func (s *Store) ClaimNext(sid string, projectID int64) (int64, error) {
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		row := tx.QueryRow(`
			SELECT id FROM tasks
			WHERE project_id=? AND status='unclaimed' AND owner_sid IS NULL
			ORDER BY created_at ASC LIMIT 1`, projectID)
		if err := row.Scan(&id); err != nil {
			if err == sql.ErrNoRows {
				id = 0
				return nil
			}
			return err
		}
		res, err := tx.Exec(`
			UPDATE tasks SET owner_sid=?, status='claimed', claim_seq=claim_seq+1, claimed_at=unixepoch()
			WHERE id=? AND owner_sid IS NULL AND status='unclaimed'`, sid, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			id = 0 // lost the race to another session; report nothing claimed
		}
		return nil
	})
	return id, err
}

// CountUnclaimed returns the number of unclaimed tasks in a project — injected
// into the session context at /fw-start.
func (s *Store) CountUnclaimed(projectID int64) (int, error) {
	var n int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM tasks WHERE project_id=? AND status='unclaimed'`, projectID).Scan(&n)
	})
	return n, err
}

// ArchiveBacklogTask removes an unstarted task from the active backlog without
// deleting its history. Only unclaimed tasks are eligible: active work must
// move through its normal lifecycle instead of disappearing from the board.
func (s *Store) ArchiveBacklogTask(taskID int64) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET status='archived' WHERE id=? AND status='unclaimed'`, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// RestoreArchivedTask returns an archived task to the unclaimed backlog. It
// remains unassigned so no agent can accidentally resume it.
func (s *Store) RestoreArchivedTask(taskID int64) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks
			SET status=CASE status WHEN 'cleared' THEN 'done' ELSE 'unclaimed' END, owner_sid=NULL
			WHERE id=? AND status IN ('archived','cleared')`, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// ClearDoneTask removes a finished task from the Done column without deleting
// it. The archived record can still be restored later from Task archive.
func (s *Store) ClearDoneTask(taskID int64) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET status='cleared', owner_sid=NULL WHERE id=? AND status='done'`, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// ErrInvalidTransition means the requested lifecycle transition doesn't
// apply to the task's current status — an API-contract violation (the one
// hard-block in this system; see plan Global Constraints), not a policy
// judgment call.
var ErrInvalidTransition = errors.New("invalid task state transition")

// RecordAgentFinal stores the final answer from the task's owning chat and
// moves the work into the owner's review column. Both changes happen in one
// transaction so the board never shows "ready" without the actual answer.
func (s *Store) RecordAgentFinal(taskID int64, sid, response string) error {
	response = strings.TrimSpace(response)
	if response == "" {
		return errors.New("final response is empty")
	}
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks
			SET status='in_review', body=?, review_at=unixepoch()
			WHERE id=? AND owner_sid=? AND status IN ('in_progress','rework')`, response, taskID, sid)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrInvalidTransition
		}
		_, err = tx.Exec(`UPDATE agents
			SET state='ended', ended_at=unixepoch(), result=?, activity_source='hook',
				last_activity='Final reply is ready for you to check', last_activity_at=unixepoch()
			WHERE task_id=? AND sid=?`, response, taskID, sid)
		return err
	})
}

// SubmitReview moves a task into in_review. Valid from in_progress (the
// normal path) or rework (the loop-back path after a Feedback verdict) —
// both are "an implementer just finished a pass on this task."
// testsPassed is NOT a gate: if false, the task still moves to in_review, but
// the dashboard shows a "tests not confirmed" warning for the human reviewer.
func (s *Store) SubmitReview(taskID int64, testsPassed bool) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET status='in_review', review_at=unixepoch(), tests_passed=?
			WHERE id=? AND status IN ('in_progress','rework')`, boolToInt(testsPassed), taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// Verdict is the single choke point into 'done' or 'rework' — the only place
// in the codebase that sets either status. Only valid from in_review.
// result must be "pass" or "fail"; anything else is a caller bug, not a
// state-transition question, so it returns a plain error, not
// ErrInvalidTransition.
func (s *Store) Verdict(taskID int64, result, reason, reviewer string) error {
	_ = reviewer // recorded via the caller's task.done/task.rework event, not a column (spec: no reviewer-identity column needed for a single-owner tool)
	if result != "pass" && result != "fail" {
		return errors.New("verdict result must be \"pass\" or \"fail\", got " + result)
	}
	return s.Write(func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if result == "pass" {
			res, err = tx.Exec(`UPDATE tasks SET status='done', done_at=unixepoch() WHERE id=? AND status='in_review'`, taskID)
		} else {
			res, err = tx.Exec(`UPDATE tasks SET status='rework', body=? WHERE id=? AND status='in_review'`, reason, taskID)
		}
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// RequeueForRevival releases a stalled task back to the pool with the
// stalled agent's partial progress folded into its body, so the NEXT
// claimant has full context. It does NOT dispatch anything -- consistent
// with the existing "queue it, next chat drains it, no unattended
// execution" rule. status becomes 'unclaimed' (not 'orphaned') so it is
// picked up by the existing ix_tasks_unclaimed index and surfaced by the
// existing unclaimed-count injection at /fw-start, exactly like any other
// queued task.
func (s *Store) RequeueForRevival(taskID int64, enrichedContext string) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`
			UPDATE tasks
			SET status='unclaimed', owner_sid=NULL, claim_seq=claim_seq+1,
			    body=COALESCE(body,'') || CASE WHEN COALESCE(body,'')='' THEN '' ELSE char(10) END || ?
			WHERE id=?`, enrichedContext, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrTaskNotFound
		}
		return nil
	})
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ReviewRoundCap is the ChatDev-style bound on reviewer<->implementer
// ping-pong (spec §1 decision #5). Hitting it means MasterReview escalates
// to the owner instead of respawning the implementer again.
const ReviewRoundCap = 3

// ErrTaskNotFound means the task id doesn't exist.
var ErrTaskNotFound = errors.New("task not found")

// SetExpectedOutput writes Master's review contract for a task. Called once
// at MasterDecompose time; NULL (never called) falls back to today's manual
// review behavior untouched.
func (s *Store) SetExpectedOutput(taskID int64, text string) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET expected_output=? WHERE id=?`, text, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrTaskNotFound
		}
		return nil
	})
}

// BumpReviewRound increments a task's review_round and returns the new
// value. The caller (MasterReview) compares the result against
// ReviewRoundCap to decide escalate-vs-retry.
func (s *Store) BumpReviewRound(taskID int64) (int, error) {
	var round int
	err := s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET review_round=review_round+1 WHERE id=?`, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrTaskNotFound
		}
		return tx.QueryRow(`SELECT review_round FROM tasks WHERE id=?`, taskID).Scan(&round)
	})
	return round, err
}
