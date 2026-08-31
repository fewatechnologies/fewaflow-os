package worktree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
)

// Simulates a crash between INSERT(state='creating') and `git worktree add`
// (package doc / plan Task 14: TestRowIsWrittenBeforeTheTreeExists) by
// inserting a 'creating' row directly, exactly as add's step 2 would leave
// it if the process died right there -- no tree, no .git, nothing for git
// to have created. Reconcile must find and remove it.
func TestReconcileRemovesOrphanCreatingRow(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "orphan")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	dev, ino, canonical, err := gitid.Identify(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := insertRow(s, Row{Path: canonical, Dev: dev, Ino: ino, ProjectID: pid, State: StateCreating}); err != nil {
		t.Fatal(err)
	}

	report, err := Reconcile(s, pid, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.OrphanRowsRemoved) != 1 || report.OrphanRowsRemoved[0] != canonical {
		t.Fatalf("OrphanRowsRemoved = %v, want [%s]", report.OrphanRowsRemoved, canonical)
	}
	if rowExists(t, s, path) {
		t.Fatal("orphan row still exists after Reconcile")
	}
}

// A 'ready' row whose tree was removed out from under the DB (e.g. by hand,
// bypassing Remove) is stale and must be cleaned up.
func TestReconcileRemovesStaleReadyRow(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")

	if _, err := Add(s, pid, nil, "sid1", repo, path, "fw/1/x"); err != nil {
		t.Fatal(err)
	}
	// Bypass Remove entirely -- delete the tree without touching the row,
	// exactly what Reconcile exists to detect.
	gitRun(t, repo, "worktree", "remove", "--force", path)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}

	report, err := Reconcile(s, pid, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.StaleRowsRemoved) != 1 {
		t.Fatalf("StaleRowsRemoved = %v, want exactly 1 entry", report.StaleRowsRemoved)
	}
	if rowExists(t, s, path) {
		t.Fatal("stale row still exists after Reconcile")
	}
}

// The dangerous case: a real worktree that git knows about but that has NO
// row at all. Until registered it is invisible to guard-worktree, which
// finds no owner and allows anything -- Reconcile must register it.
func TestReconcileFindsRogueWorktree(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	rogue := filepath.Join(t.TempDir(), "rogue")

	// Created with plain git, bypassing this package's Add entirely --
	// simulating an agent (or a human) that ran `git worktree add` by hand.
	gitRun(t, repo, "worktree", "add", rogue, "-b", "rogue-branch")

	report, err := Reconcile(s, pid, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.RogueTreesRegistered) != 1 {
		t.Fatalf("RogueTreesRegistered = %v, want exactly 1 entry", report.RogueTreesRegistered)
	}
	if !rowExists(t, s, rogue) {
		t.Fatal("rogue worktree was not registered by Reconcile")
	}
	if got := rowState(t, s, rogue); got != StateReady {
		t.Fatalf("registered rogue row state = %q, want %q", got, StateReady)
	}
}

// A clean pass over a project whose rows and trees already agree must
// report nothing and must not touch either side.
func TestReconcileIsANoOpWhenEverythingAgrees(t *testing.T) {
	s := openTestStore(t)
	pid := seedProject(t, s)
	repo := initGitRepo(t)
	path := filepath.Join(t.TempDir(), "wt1")
	if _, err := Add(s, pid, nil, "sid1", repo, path, "fw/1/x"); err != nil {
		t.Fatal(err)
	}

	report, err := Reconcile(s, pid, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.OrphanRowsRemoved)+len(report.StaleRowsRemoved)+len(report.RogueTreesRegistered) != 0 {
		t.Fatalf("expected a no-op reconcile, got %+v", report)
	}
	if !rowExists(t, s, path) {
		t.Fatal("Reconcile removed a row that was in sync with reality")
	}
}
