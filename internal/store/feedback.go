package store

import (
	"database/sql"
	"errors"
)

// FeedbackRun is an owner-requested continuation of a reviewed task. Its
// prompt is stored before execution so a daemon restart never loses feedback.
type FeedbackRun struct {
	ID       int64
	TaskID   int64
	SID      string
	Provider string
	Prompt   string
	Status   string
	Detail   string
}

var ErrFeedbackRunNotFound = errors.New("feedback run not found")

func (s *Store) CreateFeedbackRun(taskID int64, sid, provider, prompt, status, detail string) (int64, error) {
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO feedback_runs(task_id,sid,provider,prompt,status,detail) VALUES(?,?,?,?,?,?)`,
			taskID, sid, provider, prompt, status, detail)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

func (s *Store) FeedbackRun(id int64) (FeedbackRun, error) {
	var run FeedbackRun
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT id,task_id,sid,provider,prompt,status,detail FROM feedback_runs WHERE id=?`, id).
			Scan(&run.ID, &run.TaskID, &run.SID, &run.Provider, &run.Prompt, &run.Status, &run.Detail)
	})
	return run, err
}

func (s *Store) SetFeedbackRunState(id int64, from, to, detail string) error {
	return s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE feedback_runs
			SET status=?, detail=?, started_at=CASE WHEN ?='running' THEN unixepoch() ELSE started_at END,
			finished_at=CASE WHEN ? IN ('completed','failed','unsupported') THEN unixepoch() ELSE finished_at END
			WHERE id=? AND status=?`, to, detail, to, to, id, from)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrFeedbackRunNotFound
		}
		return nil
	})
}

func (s *Store) FeedbackRuns() ([]FeedbackRun, error) {
	out := []FeedbackRun{}
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT id,task_id,sid,provider,prompt,status,detail FROM feedback_runs ORDER BY id DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var run FeedbackRun
			if err := rows.Scan(&run.ID, &run.TaskID, &run.SID, &run.Provider, &run.Prompt, &run.Status, &run.Detail); err != nil {
				return err
			}
			out = append(out, run)
		}
		return rows.Err()
	})
	return out, err
}

// RequeueInterruptedFeedbackRuns makes daemon restarts recoverable. A
// systemd stop can terminate a child Codex process after it was marked
// running, so that state is never considered durable delivery.
func (s *Store) RequeueInterruptedFeedbackRuns() error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE feedback_runs SET status='queued', detail='Waiting to restart Codex continuation', started_at=NULL WHERE status='running'`)
		return err
	})
}
