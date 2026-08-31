package worktree

import (
	"fmt"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// Salvage retires row (a worktree believed abandoned -- normally because
// the daemon's reaper has just declared its owning session dead) WITHOUT
// discarding whatever work is sitting in it. Plan Task 14:
// "the reaper salvages; it never discards".
//
// If the tree is dirty, Salvage commits everything onto a fresh branch
// named salvage/task-<task>-attempt-<attempt> and returns that branch name.
// If the tree is clean, there is nothing to lose and Salvage returns "" --
// but the row is marked 'salvage' either way, because the point is that
// this attempt is OVER: a future Adopt must never hand a new session this
// same row/directory back (see Adopt below; also
// TestDeadSessionDirtyTreeIsSalvagedNotDiscarded).
//
// row.TaskID may be nil (a worktree that was never bound to a task); the
// salvage branch then falls back to salvage/worktree-<attempt> naming.
func Salvage(s *store.Store, row Row, attempt int) (string, error) {
	dirty, err := isDirty(row.Path)
	if err != nil {
		return "", fmt.Errorf("worktree.Salvage: %w", err)
	}

	var branch string
	if dirty {
		branch = salvageBranchName(row.TaskID, attempt)
		if err := commitAllOnto(row.Path, branch, row.SID, row.TaskID); err != nil {
			return "", fmt.Errorf("worktree.Salvage: %w", err)
		}
	}

	if err := setState(s, row.Path, StateSalvage); err != nil {
		return "", fmt.Errorf("worktree.Salvage: mark salvage: %w", err)
	}
	return branch, nil
}

func salvageBranchName(taskID *int64, attempt int) string {
	if taskID != nil {
		return fmt.Sprintf("salvage/task-%d-attempt-%d", *taskID, attempt)
	}
	return fmt.Sprintf("salvage/worktree-attempt-%d", attempt)
}

// isDirty reports whether path's working tree has any uncommitted change --
// modified, staged, or untracked. This runs only from the reaper's
// low-frequency salvage path, never a hook, so `git status` here does not
// violate the "never on the hot path" rule (spec §6.2's 618ms measurement
// is about PreToolUse/session-start latency).
func isDirty(path string) (bool, error) {
	out, err := runGit(path, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return false, err
	}
	return out != "", nil
}

// commitAllOnto checks out a fresh branch in the (already dirty) worktree
// at path and commits everything onto it. `git add -A` is used
// DELIBERATELY here -- the opposite context from why guard-git rewrites an
// agent's `git add -A` into explicit paths (spec §5.5): a salvage commit's
// entire purpose is to capture literally everything so a dead session's
// work is never silently lost, so scanning the whole tree is exactly right.
func commitAllOnto(path, branch, sid string, taskID *int64) error {
	if _, err := runGit(path, "checkout", "-b", branch); err != nil {
		return err
	}
	if _, err := runGit(path, "add", "-A"); err != nil {
		return err
	}
	msg := fmt.Sprintf("fw: salvage dead session %s", sid)
	if taskID != nil {
		msg = fmt.Sprintf("fw: salvage dead session %s, task %d", sid, *taskID)
	}
	_, err := runGit(path, "commit", "-m", msg)
	return err
}

// Adopt gives a task's next attempt a brand-new worktree, NEVER a reused
// one -- a fresh adopter cannot distinguish "nothing happened" from "the
// prior attempt half-rewrote 40 files" (plan Task 14:
// TestAdoptionGetsAFreshTreeWithBumpedClaimSeq). Concretely:
//
//  1. Find the task's most recent worktree row, if any.
//  2. If it is still 'ready' (i.e. its owning session died without a clean
//     Remove), Salvage it -- capturing any dirty work onto a salvage
//     branch -- then Remove the directory to reclaim disk (the disk is at
//     90%, spec §7/§10; the content survives compactly in git's object
//     store via the salvage branch, so keeping the full working copy around
//     buys nothing).
//  3. Add a FRESH worktree at a new path, checking out the SAME task
//     branch (NewBranch=false) -- the task's history continues, it does not
//     fork into a new branch every retry.
//
// The caller (the daemon, once wired) is responsible for bumping
// tasks.claim_seq; this package only owns the worktree/tree half of a
// retry, per the file-ownership split for this task.
func Adopt(s *store.Store, projectID, taskID int64, sid, repoDir, path, branch string) (Row, error) {
	history, err := ListByTask(s, taskID)
	if err != nil {
		return Row{}, fmt.Errorf("worktree.Adopt: %w", err)
	}

	if len(history) > 0 {
		prev := history[len(history)-1]
		if prev.State == StateReady {
			attempt := len(history) + 1
			if _, err := Salvage(s, prev, attempt); err != nil {
				return Row{}, fmt.Errorf("worktree.Adopt: salvage previous attempt: %w", err)
			}
		}
		if prev.State != StateCreating { // a real tree exists on disk; reclaim it
			if err := Remove(s, repoDir, prev.Path); err != nil {
				return Row{}, fmt.Errorf("worktree.Adopt: remove previous attempt: %w", err)
			}
		} else {
			// The previous attempt never got past step 2 (INSERT) -- an
			// orphan intent, not a real tree. Nothing to remove on disk
			// beyond the row itself.
			if err := deleteRow(s, prev.Path); err != nil {
				return Row{}, fmt.Errorf("worktree.Adopt: clear orphaned previous row: %w", err)
			}
		}
	}

	tid := taskID
	return add(s, projectID, &tid, sid, repoDir, path, branch, false)
}
