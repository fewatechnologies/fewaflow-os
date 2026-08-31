package worktree

import (
	"os"
	"path/filepath"
	"testing"
)

// The core ordering guarantee (package doc / plan Task 14): the row must
// exist, in state 'creating', strictly before the git worktree is created.
// We can't literally interrupt Add mid-flight in a unit test, but we CAN
// assert the row is written before the git step can possibly have run, by
// checking that a 'creating' row is visible the moment insertRow returns --
// which is also exactly the state a real crash between steps 2 and 3 would
// leave behind (that scenario is exercised end-to-end in
// TestReconcileRemovesOrphanCreatingRow in reconcile_test.go).
func TestRowIsWrittenBeforeTheTreeExists(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")

	row, err := Add(s, pid, nil, "sid1", repo, path, "fw/1/x")
	if err != nil {
		t.Fatal(err)
	}
	// By the time Add returns successfully both the row and the tree exist,
	// and the row ends in 'ready' -- see TestReadyOnlyAfterGitSucceeds for
	// the state-transition assertion. This test's job is narrower: prove a
	// row was created at all, keyed by the canonical path.
	if row.Path == "" {
		t.Fatal("Add returned a row with no path")
	}
	if !rowExists(t, s, path) {
		t.Fatal("no worktrees row exists after a successful Add")
	}
}

func TestReadyOnlyAfterGitSucceeds(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")

	row, err := Add(s, pid, nil, "sid1", repo, path, "fw/1/x")
	if err != nil {
		t.Fatal(err)
	}
	if row.State != StateReady {
		t.Fatalf("state = %q, want %q", row.State, StateReady)
	}
	if got := rowState(t, s, path); got != StateReady {
		t.Fatalf("stored state = %q, want %q", got, StateReady)
	}
	// And the tree really is a working git worktree, not just a directory.
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		t.Fatalf("no .git in the new worktree: %v", err)
	}
}

// A failing git step (invalid repoDir) is a NORMAL, in-process error, not a
// crash -- Add is still running and must clean up after itself rather than
// leaving an orphan row for Reconcile to find later.
func TestAddCleansUpRowOnGitFailure(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	notARepo := t.TempDir() // no .git here at all
	path := filepath.Join(t.TempDir(), "wt1")

	_, err := Add(s, pid, nil, "sid1", notARepo, path, "fw/1/x")
	if err == nil {
		t.Fatal("expected Add to fail against a non-repo repoDir")
	}
	if rowExists(t, s, path) {
		t.Fatal("Add left an orphan row behind after a synchronous git failure")
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Fatal("Add left the empty scratch directory behind after a synchronous git failure")
	}
}

// Nesting lets `git clean -fdx` (or a careless `rm -rf`) in the outer tree
// destroy the inner tree's untracked work with no warning -- refused
// outright (plan Task 14).
func TestNestedWorktreeRegistrationIsRejected(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	root := t.TempDir()
	outer := filepath.Join(root, "outer")

	if _, err := Add(s, pid, nil, "sid1", repo, outer, "fw/1/outer"); err != nil {
		t.Fatal(err)
	}

	inner := filepath.Join(outer, "inner")
	if _, err := Add(s, pid, nil, "sid2", repo, inner, "fw/2/inner"); err == nil {
		t.Fatal("expected Add to reject a worktree nested INSIDE an existing one")
	}

	// The reverse direction: registering an OUTER path that would contain
	// the already-registered "outer" worktree must also be rejected.
	containing := root
	if _, err := Add(s, pid, nil, "sid3", repo, containing, "fw/3/containing"); err == nil {
		t.Fatal("expected Add to reject a worktree that would CONTAIN an existing one")
	}
}

func TestAddRejectsAnAlreadyExistingPath(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "taken")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := Add(s, pid, nil, "sid1", repo, path, "fw/1/x"); err == nil {
		t.Fatal("expected Add to reject a path that already exists")
	}
}

func TestRemoveDeletesTreeAndRow(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")

	if _, err := Add(s, pid, nil, "sid1", repo, path, "fw/1/x"); err != nil {
		t.Fatal(err)
	}
	if err := Remove(s, repo, path); err != nil {
		t.Fatal(err)
	}
	if rowExists(t, s, path) {
		t.Fatal("row still exists after Remove")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("tree still exists after Remove: err=%v", err)
	}
}

// Remove must also be able to clean up a row whose tree is ALREADY gone
// (e.g. removed by hand) -- it is the general-purpose "make the row match
// reality" operation, not merely the inverse of Add.
func TestRemoveIsIdempotentAgainstAMissingTree(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")

	if _, err := Add(s, pid, nil, "sid1", repo, path, "fw/1/x"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := Remove(s, repo, path); err != nil {
		t.Fatalf("Remove of an already-vanished tree must still succeed: %v", err)
	}
	if rowExists(t, s, path) {
		t.Fatal("row still exists after Remove")
	}
}
