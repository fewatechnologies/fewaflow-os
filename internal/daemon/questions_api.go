package daemon

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
)

var errQuestionNotCurrent = errors.New("question is no longer waiting for an answer")

// POST /api/question — an agent asks the owner a question. Body:
// {project_id|root_path, task_id?, sid?, agent_id?, question, options?[]}.
// The task (if any) goes to 'blocked' — a blocked task is NOT in progress.
func (d *daemon) handleCreateQuestion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID int64    `json:"project_id"`
		RootPath  string   `json:"root_path"`
		TaskID    *int64   `json:"task_id"`
		SID       string   `json:"sid"`
		AgentID   string   `json:"agent_id"`
		Question  string   `json:"question"`
		Options   []string `json:"options"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Question == "" {
		http.Error(w, "question required", http.StatusBadRequest)
		return
	}
	projectID := req.ProjectID
	if projectID == 0 && req.RootPath != "" {
		if id, _, err := OnboardFromCwd(d.store, req.RootPath); err == nil {
			projectID = id
		}
	}
	if projectID == 0 {
		http.Error(w, "project_id or root_path required", http.StatusBadRequest)
		return
	}
	var optsJSON string
	if len(req.Options) > 0 {
		b, _ := json.Marshal(req.Options)
		optsJSON = string(b)
	}
	var id int64
	err := d.store.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO questions(project_id, task_id, sid, agent_id, asked_at, question, options_json)
			VALUES(?,?,?,?, unixepoch(), ?, ?)`,
			projectID, nullableInt64(req.TaskID), req.SID, req.AgentID, req.Question, nullString(optsJSON))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return err
		}
		if req.TaskID != nil {
			_, err = tx.Exec(`UPDATE tasks SET status='blocked' WHERE id=? AND status IN('claimed','in_progress')`, *req.TaskID)
		}
		return err
	})
	if err != nil {
		log.Printf("api/question create: %v", err)
		http.Error(w, "create failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
}

// POST /api/question/answer — the owner answers. Body: {id, answer}. Unblocks
// the task and records the Q&A in decisions so it is never asked again.
func (d *daemon) handleAnswerQuestion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     int64  `json:"id"`
		Answer string `json:"answer"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Answer == "" {
		http.Error(w, "id and answer required", http.StatusBadRequest)
		return
	}
	err := d.store.Write(func(tx *sql.Tx) error {
		var projectID int64
		var taskID sql.NullInt64
		var answeredAt sql.NullInt64
		var taskStatus sql.NullString
		var question string
		if err := tx.QueryRow(`SELECT q.project_id,q.task_id,q.question,q.answered_at,t.status
			FROM questions q LEFT JOIN tasks t ON t.id=q.task_id WHERE q.id=?`, req.ID).
			Scan(&projectID, &taskID, &question, &answeredAt, &taskStatus); err != nil {
			return err
		}
		if answeredAt.Valid || (taskID.Valid && (!taskStatus.Valid || taskStatus.String != "blocked")) {
			return errQuestionNotCurrent
		}
		if _, err := tx.Exec(`UPDATE questions SET answered_at=unixepoch(), answer=? WHERE id=?`, req.Answer, req.ID); err != nil {
			return err
		}
		if taskID.Valid {
			if _, err := tx.Exec(`UPDATE tasks SET status='in_progress', claimed_at=unixepoch() WHERE id=? AND status='blocked'`, taskID.Int64); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO decisions(project_id, at, question, decision, task_id)
			VALUES(?, unixepoch(), ?, ?, ?)`, projectID, question, req.Answer, nullInt64FromNull(taskID))
		return err
	})
	if err != nil {
		if errors.Is(err, errQuestionNotCurrent) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		log.Printf("api/question answer: %v", err)
		http.Error(w, "answer failed", http.StatusInternalServerError)
		return
	}
	d.writer.Enqueue(Event{Kind: "question.answered", Text: req.Answer})
	w.WriteHeader(http.StatusOK)
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt64FromNull(n sql.NullInt64) any {
	if n.Valid {
		return n.Int64
	}
	return nil
}
