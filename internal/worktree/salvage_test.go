package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A dirty tree's work must survive Salvage as a commit on a dedicated
// branch -- "the reaper salvages; it never discards" (plan Task 14).
func TestSalvageCommitsDirtyWorkOntoASalvageBranch(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	taskID := seedTask(t, s, pid)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")

	row, err := Add(s, pid, &taskID, "sid-dead", repo, path, "fw/1/x")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "scratch.txt"), []byte("half-done work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	branch, err := Salvage(s, row, 1)
	if err != nil {
		t.Fatal(err)
	}
	if branch == "" {
		t.Fatal("Salvage returned no branch name for a DIRTY tree")
	}
	if !strings.Contains(branch, "salvage/") || !strings.Contains(branch, "task-") {
		t.Fatalf("branch name %q doesn't look like a salvage/task-<id>-attempt-<n> name", branch)
	}

	// The commit must actually exist and contain the file.
	out := gitRun(t, path, "show", "--stat", branch)
	if !strings.Contains(out, "scratch.txt") {
		t.Fatalf("salvage commit doesn't mention scratch.txt:\n%s", out)
	}
	if got := rowState(t, s, path); got != StateSalvage {
		t.Fatalf("row state = %q, want %q", got, StateSalvage)
	}
}

// A clean tree has nothing to lose -- Salvage still retires the row (a
// future Adopt must never hand it back out) but makes no commit.
func TestSalvageOfACleanTreeMakesNoCommit(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	taskID := seedTask(t, s, pid)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")

	row, err := Add(s, pid, &taskID, "sid-dead", repo, path, "fw/1/x")
	if err != nil {
		t.Fatal(err)
	}

	branch, err := Salvage(s, row, 1)
	if err != nil {
		t.Fatal(err)
	}
	if branch != "" {
		t.Fatalf("Salvage of a CLEAN tree returned a branch name %q, want none", branch)
	}
	if got := rowState(t, s, path); got != StateSalvage {
		t.Fatalf("row state = %q, want %q", got, StateSalvage)
	}
}

// Never reuse a dead session's tree: Adopt must produce a DIFFERENT path
// (a fresh worktree), never hand back the same directory it just found
// dangling in 'ready' state.
func TestAdoptionGetsAFreshTreeNotTheOldOne(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	taskID := seedTask(t, s, pid)
	repo := initGitRepo(t)
	oldPath := filepath.Join(t.TempDir(), "attempt1")

	if _, err := Add(s, pid, &taskID, "sid-dead", repo, oldPath, "fw/1/x"); err != nil {
		t.Fatal(err)
	}

	newPath := filepath.Join(t.TempDir(), "attempt2")
	row, err := Adopt(s, pid, taskID, "sid-new", repo, newPath, "fw/1/x")
	if err != nil {
		t.Fatal(err)
	}
	if row.Path == oldPath {
		t.Fatal("Adopt returned the SAME path as the dead session's worktree")
	}
	if row.State != StateReady {
		t.Fatalf("adopted row state = %q, want %q", row.State, StateReady)
	}
	if row.SID != "sid-new" {
		t.Fatalf("adopted row sid = %q, want sid-new", row.SID)
	}
	// The old row must be gone (its tree was removed after salvage) --
	// adoption must not leave two rows racing for the same task.
	if rowExists(t, s, oldPath) {
		t.Fatal("the dead session's old worktree row still exists after Adopt")
	}
}

// If the dead session's tree was dirty, Adopt must salvage it -- not
// silently discard it -- before handing out the fresh one.
func TestDeadSessionDirtyTreeIsSalvagedNotDiscarded(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	taskID := seedTask(t, s, pid)
	repo := initGitRepo(t)
	oldPath := filepath.Join(t.TempDir(), "attempt1")

	if _, err := Add(s, pid, &taskID, "sid-dead", repo, oldPath, "fw/1/x"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldPath, "wip.txt"), []byte("in flight\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	newPath := filepath.Join(t.TempDir(), "attempt2")
	if _, err := Adopt(s, pid, taskID, "sid-new", repo, newPath, "fw/1/x"); err != nil {
		t.Fatal(err)
	}

	// The dirty work must be recoverable from a salvage branch even though
	// the old worktree directory itself is gone.
	out := gitRun(t, repo, "branch", "--list", "salvage/task-*")
	if !strings.Contains(out, "salvage/task-") {
		t.Fatalf("no salvage branch found after adopting a dirty tree; branches:\n%s", out)
	}
	branchName := strings.TrimSpace(strings.TrimPrefix(out, "*"))
	showOut := gitRun(t, repo, "show", "--stat", branchName)
	if !strings.Contains(showOut, "wip.txt") {
		t.Fatalf("salvage branch doesn't contain the dirty file:\n%s", showOut)
	}
}

// Adopt continues the SAME task branch (not a fresh one) -- a retry is a
// continuation of the task's history, not a new task.
func TestAdoptChecksOutTheExistingBranch(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	taskID := seedTask(t, s, pid)
	repo := initGitRepo(t)
	oldPath := filepath.Join(t.TempDir(), "attempt1")

	if _, err := Add(s, pid, &taskID, "sid-dead", repo, oldPath, "fw/1/x"); err != nil {
		t.Fatal(err)
	}
	// Advance the task branch beyond what a fresh `-b` create at HEAD would
	// capture, so we can tell whether Adopt reused it. Committing also
	// leaves the tree clean, so Adopt's Salvage step makes no commit here
	// and Remove can proceed without first checking out a different branch
	// (removing a linked worktree does not require that).
	commitFileInRepo(t, oldPath, "progress.txt", "progress\n")

	newPath := filepath.Join(t.TempDir(), "attempt2")
	if _, err := Adopt(s, pid, taskID, "sid-new", repo, newPath, "fw/1/x"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(newPath, "progress.txt")); err != nil {
		t.Fatalf("adopted worktree is missing progress committed on the task branch: %v", err)
	}
}

func commitFileInRepo(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", name)
	gitRun(t, dir, "commit", "-q", "-m", "progress")
}
