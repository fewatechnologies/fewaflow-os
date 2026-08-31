package gates

import (
	"strings"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

// Rewrite, don't refuse. UpdatedInput turns a hard block into a silent
// correction -- strictly better UX, and it cannot train the owner to bypass.
func TestAddAllIsRewrittenToExplicitPaths(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	d, err := GuardGit(bashIn("git add -A", "/repo"))
	if err != nil {
		t.Fatal(err)
	}
	// hook.Run checks UpdatedInput BEFORE Block (decide.go step 5 precedes
	// step 6) -- a non-empty UpdatedInput always wins and allows-with-rewrite
	// regardless of Block, so that is the field that actually governs
	// behavior here, not Block.
	got, ok := d.UpdatedInput["command"].(string)
	if !ok || got == "git add -A" {
		t.Fatalf("expected a rewritten command, got %#v", d.UpdatedInput)
	}
}

func TestForceAddIsBlocked(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	d, err := GuardGit(bashIn("git add -f config/.env", "/repo"))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("git add -f bypasses .gitignore and must be blocked")
	}
}

func TestCommitOnWrongBranchIsBlocked(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	gitRun(t, dir, "checkout", "-q", "-b", "main-typo-branch")

	capFor(t, "s-test", "fw/412/x", dir, 412)

	d, err := GuardGit(bashIn(`git commit -m "oops"`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a commit on a branch other than the session's capability.Branch must be blocked")
	}
	if len(d.UpdatedInput) != 0 {
		t.Fatal("a Block must not carry UpdatedInput -- hook.Run treats UpdatedInput as an allow")
	}
}

func TestCommitOnCorrectBranchIsAllowed(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	gitRun(t, dir, "checkout", "-q", "-b", "fw/412/x")

	capFor(t, "s-test", "fw/412/x", dir, 412)

	d, err := GuardGit(bashIn(`git commit -m "ok"`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a commit on the bound branch must be allowed: %+v", d)
	}
}

// Trailers make the ledger reconstructible from `git log --all` alone.
func TestCommitGetsFewaflowTrailers(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	gitRun(t, dir, "checkout", "-q", "-b", "fw/412/x")

	capFor(t, "s-test", "fw/412/x", dir, 412)

	d, err := GuardGit(bashIn(`git commit -m "ok"`, dir))
	if err != nil {
		t.Fatal(err)
	}
	cmd, ok := d.UpdatedInput["command"].(string)
	if !ok {
		t.Fatalf("expected a rewritten command carrying trailers, got %+v", d)
	}
	for _, want := range []string{"Fewaflow-Task: 412", "Fewaflow-Session: s-test", "Fewaflow-Fence: 3"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("expected trailer %q in rewritten command %q", want, cmd)
		}
	}
}

func TestNoCapabilityAllowsCommitWithoutBranchCheck(t *testing.T) {
	capfile.SetRoot(t.TempDir()) // no capability ever written for s-test
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")

	d, err := GuardGit(bashIn(`git commit -m "ok"`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatal("with no capability to verify against, guard-git must allow (fail open)")
	}
}

// The push destination is what actually reaches prod: deploy.yml is
// `on: push: branches: [production]`. Parse the protected refs OUT of the
// workflow files.
func TestPushToProtectedRefIsFlagged(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	commitFile(t, dir, ".github/workflows/deploy.yml", "name: Deploy\non:\n  push:\n    branches: [production]\njobs:\n  deploy:\n    runs-on: ubuntu-latest\n")

	d, err := GuardGit(bashIn("git push origin HEAD:production", dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a push to a ref that triggers a prod deploy must be caught")
	}
}

func TestPushToNonProtectedRefIsAllowed(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	commitFile(t, dir, ".github/workflows/deploy.yml", "name: Deploy\non:\n  push:\n    branches: [production]\njobs:\n  deploy:\n    runs-on: ubuntu-latest\n")

	d, err := GuardGit(bashIn("git push origin HEAD:fw/412/x", dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a push to a non-protected ref must be allowed: %+v", d)
	}
}

// A worktree created outside fw is invisible to the ownership check, so the
// check must not be opt-in.
func TestBareGitWorktreeAddIsBlocked(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	d, err := GuardGit(bashIn("git worktree add ../wt-9", "/repo"))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("worktrees must be created via `fw worktree add`")
	}
}

// It must never fire on non-git Bash -- that is what the hooks.json `if:`
// filter is for.
func TestIgnoresNonGitBash(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	if fires(GuardGit, bashIn("npm test", "/repo")) {
		t.Fatal("a non-git command must never be caught by GuardGit")
	}
}

func TestIgnoresNonBashTool(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	if fires(GuardGit, editIn("/repo/a.php", "/repo")) {
		t.Fatal("GuardGit must not fire on a non-Bash tool")
	}
}

func TestSecretPathAddIsBlocked(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	d, err := GuardGit(bashIn("git add .env", "/repo"))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("git add .env looks like a secret and must be blocked")
	}
}

func TestOrdinaryAddIsAllowed(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	if fires(GuardGit, bashIn("git add internal/gates/guardgit.go", "/repo")) {
		t.Fatal("an ordinary explicit-path add must not be caught")
	}
}
