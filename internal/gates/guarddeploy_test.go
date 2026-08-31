package gates

import (
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

func TestGuardDeployGreenDiffAutoDeploys(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	capFor(t, "s-test", "fw/1/x", dir, 1)

	writeFile(t, dir, "resources/views/dashboard.blade.php", "<div>hi</div>")

	d, err := GuardDeploy(bashIn("./deploy.sh", dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a GREEN diff must auto-deploy (allow): %+v", d)
	}
}

func TestGuardDeployRedDiffRequiresApproval(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	capFor(t, "s-test", "fw/1/x", dir, 1)

	writeFile(t, dir, "database/seeders/NewSeeder.php", "<?php // seeds prod")

	d, err := GuardDeploy(bashIn("./deploy.sh", dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a RED diff must require an owner decision (blocked, for now always -- approval wiring is later)")
	}
}

func TestGuardDeployRootDockerfileRequiresApproval(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	capFor(t, "s-test", "fw/1/x", dir, 1)

	writeFile(t, dir, "Dockerfile", "FROM php:8.3")

	d, err := GuardDeploy(bashIn("./deploy.sh", dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a root Dockerfile change must require an owner decision")
	}
}

// Deploy fails CLOSED when it cannot verify -- a missing/expired capability
// means no fence token to attribute the deploy to.
func TestDeployWithoutFenceTokenIsBlocked(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	// no capability written for s-test at all

	d, err := GuardDeploy(bashIn("./deploy.sh", dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("guard-deploy must fail CLOSED without a live capability -- it is the one gate that does (spec §5.3)")
	}
}

func TestGuardDeployPushToProtectedRefIsBlocked(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	commitFile(t, dir, ".github/workflows/deploy.yml", "name: Deploy\non:\n  push:\n    branches: [production]\njobs:\n  deploy:\n    runs-on: ubuntu-latest\n")

	d, err := GuardDeploy(bashIn("git push origin HEAD:production", dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a push to a protected ref must be flagged by guard-deploy too")
	}
}

func TestGuardDeployPushToNonProtectedRefIsAllowed(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	commitFile(t, dir, ".github/workflows/deploy.yml", "name: Deploy\non:\n  push:\n    branches: [production]\njobs:\n  deploy:\n    runs-on: ubuntu-latest\n")

	d, err := GuardDeploy(bashIn("git push origin HEAD:fw/1/x", dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a push to a non-protected ref must be allowed: %+v", d)
	}
}

func TestGuardDeployIgnoresNonDeployCommand(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	if fires(GuardDeploy, bashIn("npm test", "/repo")) {
		t.Fatal("guard-deploy must not fire on an ordinary command")
	}
}

func TestGuardDeployIgnoresNonBash(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	if fires(GuardDeploy, editIn("/repo/a.php", "/repo")) {
		t.Fatal("guard-deploy must not fire on a non-Bash tool")
	}
}
