package gates

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

func mkdirAll(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A LIVE session's tree is off-limits.
func TestBlocksEditIntoForeignWorktree(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)

	own := mkdirAll(t, filepath.Join(root, "own"))
	foreignWt := mkdirAll(t, filepath.Join(root, "foreign"))

	capFor(t, "s-self", "fw/1/x", own, 1)
	capFor(t, "s-other", "fw/2/y", foreignWt, 2)

	d, err := GuardWorktree(hookInEditAs("s-self", filepath.Join(foreignWt, "a.php")))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("an Edit into another LIVE session's worktree must be blocked")
	}
}

// Edit/Write is not enough: python -c, tee, sh -c and heredocs all write
// files.
func TestBlocksBashWriteIntoForeignWorktree(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)

	own := mkdirAll(t, filepath.Join(root, "own"))
	foreignWt := mkdirAll(t, filepath.Join(root, "foreign"))

	capFor(t, "s-self", "fw/1/x", own, 1)
	capFor(t, "s-other", "fw/2/y", foreignWt, 2)

	cmd := "echo hack > " + filepath.Join(foreignWt, "a.php")
	d, err := GuardWorktree(hookInBashAs("s-self", cmd, own))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a Bash redirection into another LIVE session's worktree must be blocked")
	}
}

// The session is bound to ONE project. A write outside it is blocked.
func TestBlocksWriteOutsideBoundProject(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)

	own := mkdirAll(t, filepath.Join(root, "own"))
	elsewhere := mkdirAll(t, filepath.Join(root, "elsewhere"))

	capFor(t, "s-self", "fw/1/x", own, 1)

	d, err := GuardWorktree(hookInEditAs("s-self", filepath.Join(elsewhere, "a.php")))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a write outside the session's bound project must be blocked")
	}
}

// Ancestor walk, not exact match: a write to /wt/x/src/a.php belongs to
// /wt/x.
func TestResolvesByNearestAncestorWorktree(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)

	own := mkdirAll(t, filepath.Join(root, "own"))
	mkdirAll(t, filepath.Join(own, "src"))

	capFor(t, "s-self", "fw/1/x", own, 1)

	d, err := GuardWorktree(hookInEditAs("s-self", filepath.Join(own, "src", "a.php")))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a write nested inside the session's own worktree must be allowed: %+v", d)
	}
}

// A symlinked path is the SAME worktree. (dev,ino), never the string.
func TestSymlinkedPathResolvesToSameWorktree(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)

	own := mkdirAll(t, filepath.Join(root, "own"))
	link := filepath.Join(root, "own-link")
	if err := os.Symlink(own, link); err != nil {
		t.Fatal(err)
	}

	capFor(t, "s-self", "fw/1/x", own, 1)

	d, err := GuardWorktree(hookInEditAs("s-self", filepath.Join(link, "a.php")))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a write via a symlink to the session's own worktree must be allowed: %+v", d)
	}
}

// A LIVE session's tree is off-limits; a DEAD one's is not.
func TestAllowsWriteIntoOwnWorktree(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)

	own := mkdirAll(t, filepath.Join(root, "own"))
	capFor(t, "s-self", "fw/1/x", own, 1)

	d, err := GuardWorktree(hookInEditAs("s-self", filepath.Join(own, "a.php")))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a write into the session's own worktree must be allowed: %+v", d)
	}
}

func TestGuardWorktreeAllowsWhenNoCapability(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)
	// no capability written for s-self at all

	if fires(GuardWorktree, hookInEditAs("s-self", "/anywhere/a.php")) {
		t.Fatal("with no capability to verify against, guard-worktree must allow (fail open)")
	}
}

func TestGuardWorktreeIgnoresRead(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)
	own := mkdirAll(t, filepath.Join(root, "own"))
	capFor(t, "s-self", "fw/1/x", own, 1)

	in := hookInEditAs("s-self", "/elsewhere/a.php")
	in.ToolName = "Read"
	if fires(GuardWorktree, in) {
		t.Fatal("guard-worktree must not fire on a Read")
	}
}
