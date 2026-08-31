package worktree

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// Report summarizes one Reconcile pass. `fw doctor` (plan Task 17) surfaces
// every field to the owner -- reconciliation fixes the DB silently, but
// what it fixed must never be silent.
type Report struct {
	// OrphanRowsRemoved are 'creating' rows whose git worktree was never
	// created -- the process died between INSERT and `git worktree add`
	// (see package doc). Harmless by construction; just cleaned up.
	OrphanRowsRemoved []string
	// StaleRowsRemoved are 'ready'/'salvage' rows whose tree no longer
	// exists on disk (removed outside this package's own Remove, e.g. by
	// hand). The row is deleted; there is nothing left to reconcile it to.
	StaleRowsRemoved []string
	// RogueTreesRegistered are real worktrees `git worktree list` reports
	// that had NO row at all -- the dangerous case (package doc): until
	// registered, guard-worktree finds no owner and allows anything. Each
	// one is inserted as an unowned, state='ready' row so it becomes
	// visible and ownable instead of invisible.
	RogueTreesRegistered []string
}

// Reconcile is the two-way check `fw doctor` runs (plan Task 14/17): rows
// without trees (stale, including orphaned intents) are removed, and trees
// without rows (rogue) are registered. repoDir is any existing working
// directory of the project's repo, used to run `git worktree list`.
func Reconcile(s *store.Store, projectID int64, repoDir string) (Report, error) {
	var report Report

	realPaths, err := gitWorktreeList(repoDir)
	if err != nil {
		return report, fmt.Errorf("worktree.Reconcile: %w", err)
	}

	rows, err := loadRows(s, projectID)
	if err != nil {
		return report, fmt.Errorf("worktree.Reconcile: %w", err)
	}

	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		clean := filepath.Clean(row.Path)
		seen[clean] = true
		if realPaths[clean] {
			continue // row and tree agree; nothing to reconcile
		}

		if err := deleteRow(s, row.Path); err != nil {
			return report, fmt.Errorf("worktree.Reconcile: delete row %s: %w", row.Path, err)
		}
		if row.State == StateCreating {
			// A leftover empty (or partially populated, if git started but
			// didn't finish) directory from add's step 1 -- clean it up too,
			// best-effort; the row is what mattered.
			os.RemoveAll(row.Path)
			report.OrphanRowsRemoved = append(report.OrphanRowsRemoved, row.Path)
		} else {
			report.StaleRowsRemoved = append(report.StaleRowsRemoved, row.Path)
		}
	}

	for p := range realPaths {
		if seen[p] {
			continue
		}
		dev, ino, canonical, err := gitid.Identify(p)
		if err != nil {
			// The tree git reports can't be stat'd right now (race, or a
			// permissions issue) -- skip it this pass rather than fail the
			// whole reconcile; it will be picked up again next time.
			continue
		}
		row := Row{Path: canonical, Dev: dev, Ino: ino, ProjectID: projectID, State: StateReady}
		if err := insertRow(s, row); err != nil {
			return report, fmt.Errorf("worktree.Reconcile: register rogue tree %s: %w", canonical, err)
		}
		report.RogueTreesRegistered = append(report.RogueTreesRegistered, canonical)
	}

	return report, nil
}

func loadRows(s *store.Store, projectID int64) ([]Row, error) {
	var out []Row
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(
			`SELECT path, dev, ino, project_id, task_id, sid, state, created_at
			   FROM worktrees WHERE project_id=?`, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Row
			var tid sql.NullInt64
			var sid sql.NullString
			if err := rows.Scan(&r.Path, &r.Dev, &r.Ino, &r.ProjectID, &tid, &sid, &r.State, &r.CreatedAt); err != nil {
				return err
			}
			if tid.Valid {
				v := tid.Int64
				r.TaskID = &v
			}
			r.SID = sid.String
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}
