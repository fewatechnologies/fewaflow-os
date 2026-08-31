package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// ErrAgentNotFound means the agent id doesn't exist — an API-contract
// check (bad/missing id), not a policy judgment call.
var ErrAgentNotFound = errors.New("agent not found")

// AgentRegistration is the provider-neutral identity an agent reports when it
// begins task-bound work. Provider/model are advisory labels, not a trust
// boundary: the daemon never infers them from a transcript or process name.
type AgentRegistration struct {
	TaskID   int64
	SID      string
	Name     string
	Role     string
	Provider string
	Model    string
}

// RegisterAgent is a subagent's mandatory first call once it starts
// task-bound work (spec: agents self-register with a name + role before
// doing anything else). Multiple agents can register against the same
// task_id over time — one row per rework attempt is expected, not an error.
func (s *Store) RegisterAgent(taskID int64, sid, name, role string) (int64, error) {
	return s.RegisterAgentWithMetadata(AgentRegistration{TaskID: taskID, SID: sid, Name: name, Role: role})
}

// RegisterAgentWithMetadata records a task-bound agent and the optional
// provider/model supplied by that agent. It intentionally has no dependence
// on a vendor-specific transcript format, so Codex, Claude, and manual
// runners all share the same workflow path.
func (s *Store) RegisterAgentWithMetadata(a AgentRegistration) (int64, error) {
	provider := a.Provider
	if provider == "" {
		provider = "unknown"
	}
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO agents(task_id, sid, name, role, provider, model, activity_source, last_activity_at, state, started_at)
			VALUES(?,?,?,?,?,?, 'reported', unixepoch(), 'running', unixepoch())`,
			a.TaskID, a.SID, a.Name, a.Role, provider, a.Model)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// ReportAgentActivity records the agent's own latest checkpoint. It is a
// heartbeat with useful human context, not a claim that the daemon observed a
// process. A blank summary is valid for a lightweight heartbeat.
func (s *Store) ReportAgentActivity(agentID int64, summary, branch string) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE agents
			SET activity_source='reported', last_activity=?, last_activity_at=unixepoch(),
				branch=CASE WHEN ?='' THEN branch ELSE ? END
			WHERE id=?`, summary, branch, branch, agentID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrAgentNotFound
		}
		return nil
	})
}

// SetAgentSteps declares (or redeclares) an agent's own step plan — a short
// list of labels it intends to complete for this task. Idempotent: calling
// it again replaces the list. steps_done is NOT reset here — it's clamped
// to the new length wherever it's read (AdvanceAgentStep), so a
// redeclaration mid-run can't silently lose progress on steps that still
// exist in the new list, nor go negative or out of range.
func (s *Store) SetAgentSteps(agentID int64, steps []string) error {
	b, err := json.Marshal(steps)
	if err != nil {
		return err
	}
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE agents SET steps_json=?, activity_source='reported', last_activity_at=unixepoch() WHERE id=?`, string(b), agentID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrAgentNotFound
		}
		return nil
	})
}

// AdvanceAgentStep marks the next declared step done, capped at the total —
// calling it past the end, or before any steps are declared, is a no-op on
// the count (an agent slightly miscounting its own steps must not break).
// If branch is non-empty, it's recorded regardless of whether any steps
// exist yet — reporting a branch and declaring a plan are independent.
func (s *Store) AdvanceAgentStep(agentID int64, branch string) error {
	return s.Write(func(tx *sql.Tx) error {
		var stepsJSON sql.NullString
		err := tx.QueryRow(`SELECT steps_json FROM agents WHERE id=?`, agentID).Scan(&stepsJSON)
		if err == sql.ErrNoRows {
			return ErrAgentNotFound
		}
		if err != nil {
			return err
		}
		var steps []string
		if stepsJSON.Valid && stepsJSON.String != "" {
			_ = json.Unmarshal([]byte(stepsJSON.String), &steps)
		}
		if len(steps) > 0 {
			if _, err := tx.Exec(`UPDATE agents SET steps_done=MIN(steps_done+1,?) WHERE id=?`, len(steps), agentID); err != nil {
				return err
			}
		}
		if branch != "" {
			if _, err := tx.Exec(`UPDATE agents SET branch=? WHERE id=?`, branch, agentID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE agents SET activity_source='reported', last_activity_at=unixepoch() WHERE id=?`, agentID); err != nil {
			return err
		}
		return nil
	})
}

// RestartTripThreshold is the OTP-style circuit-breaker limit: the 3rd
// revival inside the window trips the breaker.
const RestartTripThreshold = 3

// SetComplexity records Master's model-tier judgment for an agent
// ('simple'|'standard'|'heavy'), written at decomposition time.
func (s *Store) SetComplexity(agentID int64, complexity string) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE agents SET complexity=? WHERE id=?`, complexity, agentID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrAgentNotFound
		}
		return nil
	})
}

// BumpRestartCount implements the OTP-style intensity/period circuit
// breaker: if the current window (restart_window_start to +windowSeconds)
// has expired, it starts a fresh window at count 1; otherwise it increments
// within the existing window. tripped is true once the returned count
// reaches RestartTripThreshold -- the caller must stop reviving and
// escalate instead.
func (s *Store) BumpRestartCount(agentID int64, windowSeconds int64) (count int, tripped bool, err error) {
	err = s.Write(func(tx *sql.Tx) error {
		var curCount int
		var windowStart sql.NullInt64
		if e := tx.QueryRow(`SELECT restart_count, restart_window_start FROM agents WHERE id=?`, agentID).
			Scan(&curCount, &windowStart); e != nil {
			if e == sql.ErrNoRows {
				return ErrAgentNotFound
			}
			return e
		}

		now := int64(0)
		if e := tx.QueryRow(`SELECT unixepoch()`).Scan(&now); e != nil {
			return e
		}

		var newCount int
		expired := !windowStart.Valid || (now-windowStart.Int64) > windowSeconds
		if expired {
			newCount = 1
			if _, e := tx.Exec(`UPDATE agents SET restart_count=1, restart_window_start=? WHERE id=?`, now, agentID); e != nil {
				return e
			}
		} else {
			newCount = curCount + 1
			if _, e := tx.Exec(`UPDATE agents SET restart_count=? WHERE id=?`, newCount, agentID); e != nil {
				return e
			}
		}
		count = newCount
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	tripped = count >= RestartTripThreshold
	return count, tripped, err
}

// SetLastStallSignature records ClassifyStall's diagnosis for the revived
// agent, so it's visible in the Supervisor tab and available to fold into
// the next revival's context.
func (s *Store) SetLastStallSignature(agentID int64, sig string) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE agents SET last_stall_signature=? WHERE id=?`, sig, agentID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrAgentNotFound
		}
		return nil
	})
}

// ResetRestartCount clears an agent's circuit-breaker state -- called when
// the task is manually reclaimed after an escalation (never reset on a
// timer alone).
func (s *Store) ResetRestartCount(agentID int64) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE agents SET restart_count=0, restart_window_start=NULL WHERE id=?`, agentID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrAgentNotFound
		}
		return nil
	})
}
