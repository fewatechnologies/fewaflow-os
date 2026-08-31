package daemon

import (
	"database/sql"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// feedbackCommand is indirected for focused runner tests. It deliberately
// uses Codex's supported resume interface instead of terminal-key injection:
// a terminal's PTY is not a safe or portable control API.
var feedbackCommand = func(cwd, sid, prompt string) *exec.Cmd {
	cmd := exec.Command("codex", "exec", "resume", sid, prompt)
	cmd.Dir = cwd
	return cmd
}

// queueOwnerFeedback persists an owner remark, then starts a Codex continuation
// only when the task is attached to a Codex chat. Other providers remain
// visible as unsupported rather than silently pretending feedback was sent.
func (d *daemon) queueOwnerFeedback(taskID int64, reason string) {
	var sid, provider, sessionState, cwd, repoPath, root string
	err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT COALESCE(t.owner_sid,''), COALESCE(s.provider,''), COALESCE(s.state,''), COALESCE(s.cwd,''), COALESCE(r.path,''), p.root_path
			FROM tasks t JOIN projects p ON p.id=t.project_id
			LEFT JOIN repos r ON r.id=t.repo_id
			LEFT JOIN sessions s ON s.sid=t.owner_sid WHERE t.id=?`, taskID).Scan(&sid, &provider, &sessionState, &cwd, &repoPath, &root)
	})
	if err != nil {
		log.Printf("feedback: task %d lookup: %v", taskID, err)
		return
	}
	cwd = feedbackWorkingDir(cwd, repoPath, root)
	prompt := fmt.Sprintf("Owner feedback for task #%d:\n\n%s\n\nContinue this task. Inspect the current work, make the requested changes, run relevant checks, then submit it for review.", taskID, strings.TrimSpace(reason))
	status, detail := "queued", "Waiting to start Codex continuation"
	if sid == "" {
		status, detail = "unsupported", "No terminal session is attached to this task"
	} else if provider != "codex" {
		status, detail = "unsupported", "Automatic continuation is currently available for Codex terminals only"
	} else if sessionState == "live" {
		// A live interactive Codex terminal owns its thread store. Starting a
		// second `codex exec resume` writer is rejected by Codex, so preserve
		// the feedback until the app-server live-message path is enabled.
		status, detail = "waiting", "Waiting for delivery to the active Codex terminal"
	}
	runID, err := d.store.CreateFeedbackRun(taskID, sid, provider, prompt, status, detail)
	if err != nil {
		log.Printf("feedback: task %d queue: %v", taskID, err)
		return
	}
	d.writer.Enqueue(Event{TaskID: &taskID, SID: sid, Kind: "task.feedback_queued", Text: detail})
	if status == "queued" {
		d.runFeedbackContinuation(runID, cwd)
	}
}

// feedbackWorkingDir never lets a stale terminal cwd send work into an
// unrelated directory. A linked repository is the best task-scoped location;
// a session cwd is used only when it is inside that repository/project.
func feedbackWorkingDir(sessionCWD, repoPath, projectRoot string) string {
	cleanRepo := filepath.Clean(repoPath)
	cleanRoot := filepath.Clean(projectRoot)
	cleanCWD := filepath.Clean(sessionCWD)
	if cleanCWD != "." && (isWithin(cleanRepo, cleanCWD) || isWithin(cleanRoot, cleanCWD)) {
		return cleanCWD
	}
	if cleanRepo != "." && cleanRepo != "" {
		return cleanRepo
	}
	return cleanRoot
}

func isWithin(root, path string) bool {
	if root == "" || root == "." || path == "" || path == "." {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (d *daemon) runFeedbackContinuation(runID int64, cwd string) {
	go func() {
		run, err := d.store.FeedbackRun(runID)
		if err != nil || run.Status != "queued" {
			return
		}
		if err := d.store.SetFeedbackRunState(runID, "queued", "running", "Sent to Codex; work is continuing"); err != nil {
			return
		}
		if err := d.markFeedbackTaskWorking(run.TaskID, run.SID); err != nil {
			_ = d.store.SetFeedbackRunState(runID, "running", "failed", "Could not return task to progress: "+err.Error())
			return
		}
		d.writer.Enqueue(Event{TaskID: &run.TaskID, SID: run.SID, Kind: "task.feedback_sent", Text: "Owner feedback sent to Codex"})
		cmd := feedbackCommand(cwd, run.SID, run.Prompt)
		out, err := cmd.CombinedOutput()
		if err != nil {
			detail := "Codex continuation failed: " + err.Error()
			if text := boundedFeedbackOutput(string(out)); text != "" {
				detail += " — " + text
			}
			_ = d.store.SetFeedbackRunState(runID, "running", "failed", detail)
			if waitErr := d.markFeedbackTaskWaiting(run.TaskID, run.SID); waitErr != nil {
				log.Printf("feedback: task %d return to rework: %v", run.TaskID, waitErr)
			}
			d.writer.Enqueue(Event{TaskID: &run.TaskID, SID: run.SID, Kind: "task.feedback_failed", Text: "Codex continuation failed"})
			return
		}
		if err := d.store.SetFeedbackRunState(runID, "running", "completed", "Codex continuation finished"); err != nil {
			log.Printf("feedback: run %d complete: %v", runID, err)
		}
		d.writer.Enqueue(Event{TaskID: &run.TaskID, SID: run.SID, Kind: "task.feedback_completed", Text: "Codex feedback run finished"})
	}()
}

func boundedFeedbackOutput(out string) string {
	const max = 1200
	out = strings.TrimSpace(out)
	if len(out) > max {
		out = out[len(out)-max:]
	}
	return out
}

func (d *daemon) markFeedbackTaskWaiting(taskID int64, sid string) error {
	return d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET status='rework' WHERE id=? AND status='in_progress'`, taskID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE agents SET state='waiting', last_activity='Feedback delivery failed; waiting to retry', last_activity_at=unixepoch() WHERE task_id=? AND sid=?`, taskID, sid)
		return err
	})
}

func (d *daemon) resumeFeedbackContinuations() {
	if err := d.store.RequeueInterruptedFeedbackRuns(); err != nil {
		log.Printf("feedback: requeue interrupted runs: %v", err)
		return
	}
	runs, err := d.store.FeedbackRuns()
	if err != nil {
		log.Printf("feedback: list queued runs: %v", err)
		return
	}
	for _, run := range runs {
		if run.Status != "queued" || run.Provider != "codex" {
			continue
		}
		var cwd, repoPath, root string
		err := d.store.Read(func(db *sql.DB) error {
			return db.QueryRow(`SELECT COALESCE(s.cwd,''), COALESCE(r.path,''), p.root_path FROM tasks t JOIN projects p ON p.id=t.project_id LEFT JOIN repos r ON r.id=t.repo_id LEFT JOIN sessions s ON s.sid=t.owner_sid WHERE t.id=?`, run.TaskID).Scan(&cwd, &repoPath, &root)
		})
		if err != nil {
			log.Printf("feedback: run %d cwd lookup: %v", run.ID, err)
			continue
		}
		cwd = feedbackWorkingDir(cwd, repoPath, root)
		d.runFeedbackContinuation(run.ID, cwd)
	}
}

func (d *daemon) markFeedbackTaskWorking(taskID int64, sid string) error {
	return d.store.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET status='in_progress' WHERE id=? AND status='rework'`, taskID)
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
		_, err = tx.Exec(`UPDATE agents SET state='running', ended_at=NULL, result=NULL, activity_source='hook',
			last_activity='Working on owner feedback', last_activity_at=unixepoch() WHERE task_id=? AND sid=?`, taskID, sid)
		return err
	})
}
