package daemon

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
)

// handleMoveSessionProject lets the owner correct a chat's project from the
// dashboard. The live session and its current work card move together, so the
// board never shows the chat in one project and its task in another.
func (d *daemon) handleMoveSessionProject(w http.ResponseWriter, r *http.Request) {
	sid := strings.TrimSpace(r.PathValue("sid"))
	var req struct {
		ProjectID int64 `json:"project_id"`
	}
	if sid == "" || json.NewDecoder(r.Body).Decode(&req) != nil || req.ProjectID <= 0 {
		http.Error(w, "session and project are required", http.StatusBadRequest)
		return
	}

	err := d.store.Write(func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRow(`SELECT 1 FROM projects WHERE id=?`, req.ProjectID).Scan(&exists); err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE sessions SET project_id=?, repo_id=NULL WHERE sid=? AND state='live'`, req.ProjectID, sid)
		if err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.Exec(`UPDATE tasks SET project_id=?, repo_id=NULL
			WHERE owner_sid=? AND status IN ('in_progress','in_review','rework','blocked')`, req.ProjectID, sid)
		return err
	})
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "live session or project not found", http.StatusNotFound)
		} else {
			http.Error(w, "move failed", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "project_id": req.ProjectID})
}
