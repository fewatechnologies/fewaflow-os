package daemon

import (
	"database/sql"
	"fmt"
	"os"
	"time"
)

// startSessionCtx keeps each live session's cwd/branch/worktree accurate by
// reading /proc/<pid>/cwd directly — so a chat that was already running before
// it registered still shows the real branch it's on, without waiting for it to
// re-register. This is what makes the board "what is it actually working on".
func (d *daemon) startSessionCtx(stop <-chan struct{}) {
	t := time.NewTicker(12 * time.Second)
	defer t.Stop()
	d.refreshSessionCtx()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			d.refreshSessionCtx()
		}
	}
}

func (d *daemon) refreshSessionCtx() {
	type live struct {
		sid string
		pid int
	}
	var sessions []live
	_ = d.store.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT sid, pid FROM sessions WHERE state IN('live','suspect')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s live
			if err := rows.Scan(&s.sid, &s.pid); err != nil {
				return err
			}
			sessions = append(sessions, s)
		}
		return rows.Err()
	})

	for _, s := range sessions {
		cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", s.pid))
		if err != nil || cwd == "" {
			continue // process gone, or different host — leave what we have
		}
		branch, worktree := sessionContext(cwd)
		_ = d.store.Write(func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE sessions SET cwd=?, branch=?, worktree=? WHERE sid=?`,
				cwd, branch, worktree, s.sid)
			return err
		})
	}
}
