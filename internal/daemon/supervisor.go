package daemon

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/master"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// staleAgent identifies a running agent whose task has gone quiet.
type staleAgent struct {
	AgentID int64
	TaskID  int64
	SID     string
}

// FindStale implements the readiness half of the liveness/readiness split:
// a session can be alive (its process is running -- reaper.go's job) but
// not ready (its active agent has produced no events row in the last
// staleAfterSeconds). started_at is used as a floor so a brand-new agent
// with zero events yet isn't flagged before it's had any real chance to
// produce its first one -- a healthy agent registered seconds ago should
// not look identical to one that's been silent for the full stall window.
func FindStale(s *store.Store, staleAfterSeconds int64) ([]staleAgent, error) {
	var out []staleAgent
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`
			SELECT a.id, a.task_id, a.sid
			FROM agents a
			WHERE a.state = 'running'
			  AND (unixepoch() - a.started_at) > ?
			  AND NOT EXISTS (
			    SELECT 1 FROM events e
			    WHERE e.task_id = a.task_id
			      AND e.at > unixepoch() - ?
			  )`, staleAfterSeconds, staleAfterSeconds)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sa staleAgent
			if err := rows.Scan(&sa.AgentID, &sa.TaskID, &sa.SID); err != nil {
				return err
			}
			out = append(out, sa)
		}
		return rows.Err()
	})
	return out, err
}

// requeueWindowSeconds is the circuit breaker's window (default: 3
// revivals in 10 minutes trips it).
const requeueWindowSeconds = 600

// Requeue is the Supervisor's bounded self-healing action for one stale
// agent. It NEVER spawns a new working session -- it re-decomposes for
// fresh context and releases the task back to 'unclaimed'
// (RequeueForRevival), consistent with the existing "queue it, next chat
// drains it" rule. In shadow mode it only logs what it would do, per the
// same rollout discipline every gate uses.
func Requeue(s *store.Store, w *Writer, sa staleAgent) (action string, err error) {
	var status string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, sa.TaskID).Scan(&status)
	})
	if err != nil {
		return "", fmt.Errorf("supervisor.Requeue: load task %d status: %w", sa.TaskID, err)
	}
	if status != "in_progress" {
		// The task moved past a revivable state since FindStale's read (it
		// completed via a separate path, is already blocked, is awaiting
		// review, etc.) -- do nothing rather than clobber it. agents.state
		// is never written away from 'running' anywhere in this codebase,
		// so FindStale will keep re-flagging a finished task's stale-looking
		// agent row forever; this guard is what actually stops Requeue from
		// acting on it.
		return "skipped-terminal", nil
	}

	mode, err := s.GateMode("supervisor-revive")
	if err != nil {
		return "", fmt.Errorf("supervisor.Requeue: GateMode: %w", err)
	}

	if mode != "enforce" {
		if err := logSupervisorEvent(w, sa, "supervisor.would_requeue"); err != nil {
			return "", err
		}
		return "shadow-logged", nil
	}

	count, tripped, err := s.BumpRestartCount(sa.AgentID, requeueWindowSeconds)
	if err != nil {
		return "", fmt.Errorf("supervisor.Requeue: BumpRestartCount: %w", err)
	}

	if tripped {
		if err := blockTaskForEscalation(s, sa.TaskID); err != nil {
			return "", err
		}
		if err := logSupervisorEvent(w, sa, "supervisor.escalated"); err != nil {
			return "", err
		}
		if err := notifyOwner(fmt.Sprintf("task %d blocked: %d revivals in %ds, needs you", sa.TaskID, count, requeueWindowSeconds)); err != nil {
			log.Printf("supervisor: notifyOwner failed for task %d: %v", sa.TaskID, err)
		}
		log.Printf("supervisor: task %d escalated after %d revivals", sa.TaskID, count)
		return "escalated", nil
	}

	if err := master.Decompose(s, sa.TaskID); err != nil {
		if errors.Is(err, store.ErrMasterUnavailable) {
			return blockForMasterUnavailable(s, w, sa)
		}
		return "", fmt.Errorf("supervisor.Requeue: master.Decompose: %w", err)
	}
	if err := s.RequeueForRevival(sa.TaskID, fmt.Sprintf("supervisor: agent %d stalled, revival attempt %d", sa.AgentID, count)); err != nil {
		return "", fmt.Errorf("supervisor.Requeue: RequeueForRevival: %w", err)
	}
	if err := logSupervisorEvent(w, sa, "supervisor.requeued"); err != nil {
		return "", err
	}
	return "requeued", nil
}

func blockTaskForEscalation(s *store.Store, taskID int64) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='blocked' WHERE id=?`, taskID)
		return err
	})
}

// project_id is intentionally left NULL here; every event carries task_id,
// so project_id is recoverable via a join to tasks at read time if a
// future consumer needs to filter by it.
//
// This goes through the SAME Writer.Enqueue -> batched-commit -> onFlush
// live-delivery path every other event kind (task.created, question.answered,
// etc.) already uses -- a raw store.Write INSERT would persist the row but
// never reach a connected /events client, since only Writer's onFlush hook
// is wired to broadcastEvent. Enqueue is non-blocking and best-effort (an
// event is worth strictly less than a stalled caller), so there is nothing
// to return here beyond a placeholder error for call-site compatibility.
func logSupervisorEvent(w *Writer, sa staleAgent, kind string) error {
	return logSupervisorEventWithText(w, sa, kind, "")
}

func logSupervisorEventWithText(w *Writer, sa staleAgent, kind, text string) error {
	taskID := sa.TaskID
	w.Enqueue(Event{TaskID: &taskID, SID: sa.SID, Kind: kind, Text: text})
	return nil
}

// blockForMasterUnavailable is the shared landing spot for Requeue and
// requeueWithDiagnosis when master.Decompose reports store.ErrMasterUnavailable:
// a tripped Master breaker is a systemic failure, not a per-task one, so the
// task is blocked with a distinct reason rather than retried or folded into
// the ordinary per-agent escalation path.
//
// TODO: this only blocks and announces -- there is no recovery path that
// revisits blocked-for-master_unavailable tasks once the owner calls
// POST /api/master/reset. Wiring that up is a real design decision (which
// tasks to retry, in what order, whether to re-decompose) beyond this
// fixup's scope.
func blockForMasterUnavailable(s *store.Store, w *Writer, sa staleAgent) (string, error) {
	if err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='blocked' WHERE id=?`, sa.TaskID)
		return err
	}); err != nil {
		return "", err
	}
	reason := "master circuit breaker tripped, calls paused pending owner reset"
	if err := logSupervisorEventWithText(w, sa, "master.breaker_tripped", reason); err != nil {
		return "", err
	}
	if err := notifyOwner(fmt.Sprintf("task %d blocked: %s", sa.TaskID, reason)); err != nil {
		log.Printf("supervisor: notifyOwner failed for task %d: %v", sa.TaskID, err)
	}
	return "master_unavailable", nil
}

// StallSignature classifies WHY an agent that IS producing events is still
// making no real progress. An empty StallSignature ("") from ClassifyStall
// means the window shows real progress -- the caller must NOT revive.
//
// NOTE: events.kind is free-text -- populated by whatever a caller passes to
// Writer.Enqueue (POST /hook accepts an arbitrary client-supplied "kind",
// defaulting to "hook" when empty; the daemon's own internal callers use
// values like "task.created"/"task.in_review"/"supervisor.*"). There is no
// fixed enum to join against, and nothing in this codebase today actually
// writes "tool_use" or "error" as a kind -- those are this classifier's own
// assumed vocabulary for a future real hook integration. The checks below
// match on substrings deliberately, not exact equality, and MUST be
// re-verified against a real transcript's actual kind values once hooks are
// wired to /hook for real, before this is trusted in enforce mode.
type StallSignature string

const (
	StallLoop          StallSignature = "loop"
	StallRepeatedError StallSignature = "repeated_error"
	StallMonologue     StallSignature = "monologue"
	StallPingPong      StallSignature = "ping_pong"
	StallContextBlowup StallSignature = "context_blowup"
)

// FindUnhealthy is FindStale's complement: running agents whose task HAS
// produced events in the stall window (so FindStale's pure-silence check
// does not flag them), for ClassifyStall to examine. Neither detector
// subsumes the other.
//
// The EXISTS check excludes the supervisor's own diagnostic rows
// (logSupervisorEvent writes kind values like "supervisor.requeued" and
// "master.breaker_tripped" into the SAME task_id) -- otherwise a previous
// tick's own logging would count as "recent activity" forever, permanently
// masking a genuinely silent agent from both FindStale (no longer silent)
// and this detector (its own noise reads as real progress).
func FindUnhealthy(s *store.Store, staleAfterSeconds int64) ([]staleAgent, error) {
	var out []staleAgent
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`
			SELECT a.id, a.task_id, a.sid
			FROM agents a
			WHERE a.state = 'running'
			  AND (unixepoch() - a.started_at) > ?
			  AND EXISTS (
			    SELECT 1 FROM events e
			    WHERE e.task_id = a.task_id
			      AND e.at > unixepoch() - ?
			      AND e.kind NOT LIKE 'supervisor.%' AND e.kind NOT LIKE 'master.%'
			  )`, staleAfterSeconds, staleAfterSeconds)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sa staleAgent
			if err := rows.Scan(&sa.AgentID, &sa.TaskID, &sa.SID); err != nil {
				return err
			}
			out = append(out, sa)
		}
		return rows.Err()
	})
	return out, err
}

type stallEventRow struct {
	Kind, Text string
	At         int64
}

// ClassifyStall examines the stall window's events for one FindUnhealthy
// candidate and returns the matched signature plus a short diagnostic string
// (folded into the revival's re-decompose context, so the fresh agent is
// told WHAT kind of stuck it's fixing, not just handed the same prompt
// again). Checks run in a fixed priority order; the first match wins. A
// window with no match at all is real progress -- sig=="" and the caller
// must not revive.
func ClassifyStall(s *store.Store, sa staleAgent, staleAfterSeconds int64) (sig StallSignature, diagnostic string, err error) {
	var rows []stallEventRow
	err = s.Read(func(db *sql.DB) error {
		r, err := db.Query(`
			SELECT kind, text, at FROM events
			WHERE task_id=? AND at > unixepoch()-?
			  AND kind NOT LIKE 'supervisor.%' AND kind NOT LIKE 'master.%'
			ORDER BY at ASC, id ASC`,
			sa.TaskID, staleAfterSeconds)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var er stallEventRow
			if err := r.Scan(&er.Kind, &er.Text, &er.At); err != nil {
				return err
			}
			rows = append(rows, er)
		}
		return r.Err()
	})
	if err != nil {
		return "", "", fmt.Errorf("ClassifyStall: load events: %w", err)
	}

	if sig, diag, ok := classifyRepeatedError(rows); ok {
		return sig, diag, nil
	}
	if sig, diag, ok := classifyLoop(rows); ok {
		return sig, diag, nil
	}
	if sig, diag, ok := classifyMonologue(rows); ok {
		return sig, diag, nil
	}

	pingPong, err := classifyPingPong(s, sa.TaskID)
	if err != nil {
		return "", "", fmt.Errorf("ClassifyStall: classifyPingPong: %w", err)
	}
	if pingPong {
		return StallPingPong, "review_round advancing with no step progress", nil
	}

	blowup, err := classifyContextBlowup(s, sa.AgentID)
	if err != nil {
		return "", "", fmt.Errorf("ClassifyStall: classifyContextBlowup: %w", err)
	}
	if blowup {
		return StallContextBlowup, "steps_json growing far ahead of steps_done", nil
	}

	return "", "", nil
}

// stallErrorThreshold/stallLoopThreshold/stallMonologueThreshold are
// defaults, not final -- flagged as tunable after a week of real signal,
// same discipline v1 used for its own 8-minute stall window and
// 3-in-10-minute breaker threshold.
const (
	stallErrorThreshold     = 3
	stallLoopThreshold      = 3
	stallMonologueThreshold = 5
)

func classifyRepeatedError(rows []stallEventRow) (StallSignature, string, bool) {
	if len(rows) < stallErrorThreshold {
		return "", "", false
	}
	tail := rows[len(rows)-stallErrorThreshold:]
	for _, r := range tail {
		if r.Kind != "error" {
			return "", "", false
		}
	}
	return StallRepeatedError, tail[len(tail)-1].Text, true
}

func classifyLoop(rows []stallEventRow) (StallSignature, string, bool) {
	if len(rows) < stallLoopThreshold {
		return "", "", false
	}
	tail := rows[len(rows)-stallLoopThreshold:]
	first := tail[0].Kind + "|" + normalizeStallText(tail[0].Text)
	for _, r := range tail[1:] {
		if r.Kind+"|"+normalizeStallText(r.Text) != first {
			return "", "", false
		}
	}
	return StallLoop, tail[0].Kind + ": " + tail[0].Text, true
}

func classifyMonologue(rows []stallEventRow) (StallSignature, string, bool) {
	if len(rows) < stallMonologueThreshold {
		return "", "", false
	}
	tail := rows[len(rows)-stallMonologueThreshold:]
	for _, r := range tail {
		if strings.Contains(strings.ToLower(r.Kind), "tool") {
			return "", "", false
		}
	}
	return StallMonologue, "no tool-shaped event in the last " + fmt.Sprint(stallMonologueThreshold) + " events", true
}

// classifyPingPong reads tasks.review_round/status directly rather than
// events -- a reviewer<->implementer bounce is visible in the task row, not
// the event log.
func classifyPingPong(s *store.Store, taskID int64) (bool, error) {
	var round int
	var status string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT review_round, status FROM tasks WHERE id=?`, taskID).Scan(&round, &status)
	})
	if err != nil {
		return false, err
	}
	return round >= 2 && status == "rework", nil
}

// classifyContextBlowup compares queued vs. completed steps for the agent's
// existing steps_json/steps_done tracking -- a large, growing gap means the
// agent keeps queuing new steps without finishing old ones.
func classifyContextBlowup(s *store.Store, agentID int64) (bool, error) {
	var stepsJSON string
	var stepsDone int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT IFNULL(steps_json,''), steps_done FROM agents WHERE id=?`, agentID).Scan(&stepsJSON, &stepsDone)
	})
	if err != nil {
		return false, err
	}
	if stepsJSON == "" {
		return false, nil
	}
	var steps []string
	if err := json.Unmarshal([]byte(stepsJSON), &steps); err != nil {
		return false, nil // malformed steps_json is not this check's problem to report
	}
	const contextBlowupGap = 10
	return len(steps)-stepsDone >= contextBlowupGap, nil
}

func normalizeStallText(s string) string {
	return strings.TrimSpace(strings.ToLower(s))
}

// ReviveWithDiagnosis is what the reap tick calls for FindUnhealthy
// candidates, in place of calling Requeue directly: it classifies the stall
// first, skips healthy windows (sig==""), and folds the diagnosis into the
// same enriched-context path Requeue already uses.
func ReviveWithDiagnosis(s *store.Store, w *Writer, sa staleAgent, staleAfterSeconds int64) (action string, err error) {
	sig, diagnostic, err := ClassifyStall(s, sa, staleAfterSeconds)
	if err != nil {
		return "", fmt.Errorf("ReviveWithDiagnosis: ClassifyStall: %w", err)
	}
	if sig == "" {
		return "healthy", nil // real progress -- do not revive
	}
	if err := s.SetLastStallSignature(sa.AgentID, string(sig)); err != nil {
		return "", fmt.Errorf("ReviveWithDiagnosis: SetLastStallSignature: %w", err)
	}
	return requeueWithDiagnosis(s, w, sa, sig, diagnostic)
}

// requeueWithDiagnosis mirrors Requeue's terminal-status guard,
// shadow/enforce split, and circuit-breaker logic, but enriches the context
// with the stall signature and diagnostic before calling master.Decompose
// again, instead of passing the bare partial output alone.
func requeueWithDiagnosis(s *store.Store, w *Writer, sa staleAgent, sig StallSignature, diagnostic string) (action string, err error) {
	var status string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM tasks WHERE id=?`, sa.TaskID).Scan(&status)
	})
	if err != nil {
		return "", fmt.Errorf("requeueWithDiagnosis: load task %d status: %w", sa.TaskID, err)
	}
	if status != "in_progress" {
		// Same guard as Requeue: the task may have moved past a revivable
		// state (agents.state is never written away from 'running', so a
		// FindUnhealthy candidate can be just as stale-looking as a
		// FindStale one after the task finished via another path).
		return "skipped-terminal", nil
	}

	mode, err := s.GateMode("supervisor-revive")
	if err != nil {
		return "", fmt.Errorf("requeueWithDiagnosis: GateMode: %w", err)
	}
	if mode != "enforce" {
		if err := logSupervisorEvent(w, sa, "supervisor.stall_signature"); err != nil {
			return "", err
		}
		return "shadow-logged", nil
	}

	count, tripped, err := s.BumpRestartCount(sa.AgentID, requeueWindowSeconds)
	if err != nil {
		return "", fmt.Errorf("requeueWithDiagnosis: BumpRestartCount: %w", err)
	}
	if tripped {
		if err := blockTaskForEscalation(s, sa.TaskID); err != nil {
			return "", err
		}
		if err := logSupervisorEvent(w, sa, "supervisor.escalated"); err != nil {
			return "", err
		}
		return "escalated", nil
	}

	if err := master.Decompose(s, sa.TaskID); err != nil {
		if errors.Is(err, store.ErrMasterUnavailable) {
			return blockForMasterUnavailable(s, w, sa)
		}
		return "", fmt.Errorf("requeueWithDiagnosis: master.Decompose: %w", err)
	}
	ctx := fmt.Sprintf("supervisor: agent %d stalled (%s: %s), revival attempt %d", sa.AgentID, sig, diagnostic, count)
	if err := s.RequeueForRevival(sa.TaskID, ctx); err != nil {
		return "", fmt.Errorf("requeueWithDiagnosis: RequeueForRevival: %w", err)
	}
	if err := logSupervisorEvent(w, sa, "supervisor.requeued"); err != nil {
		return "", err
	}
	return "requeued", nil
}
