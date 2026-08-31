package gates

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

// bashIn builds a PreToolUse-shaped hook.In for a Bash command, matching what
// the replay harness (Task 7) would feed a gate from a real transcript.
func bashIn(command, cwd string) hook.In {
	return hook.In{
		SessionID: "s-test", Cwd: cwd, ToolName: "Bash",
		ToolInput: map[string]any{"command": command},
	}
}

func editIn(filePath, cwd string) hook.In {
	return hook.In{
		SessionID: "s-test", Cwd: cwd, ToolName: "Edit",
		ToolInput: map[string]any{"file_path": filePath},
	}
}

func writeIn(filePath, cwd string) hook.In {
	return hook.In{
		SessionID: "s-test", Cwd: cwd, ToolName: "Write",
		ToolInput: map[string]any{"file_path": filePath},
	}
}

// hookInEditAs/hookInBashAs let guard-worktree tests control SessionID
// explicitly, since ownership checks are meaningless without distinct
// sessions to compare.
func hookInEditAs(sid, filePath string) hook.In {
	return hook.In{
		SessionID: sid, ToolName: "Edit",
		ToolInput: map[string]any{"file_path": filePath},
	}
}

func hookInBashAs(sid, command, cwd string) hook.In {
	return hook.In{
		SessionID: sid, Cwd: cwd, ToolName: "Bash",
		ToolInput: map[string]any{"command": command},
	}
}

// fires reports whether a gate would act on the input -- either by blocking
// or by rewriting. Mirrors the plan's pseudocode helper of the same name.
func fires(fn func(hook.In) (hook.Decision, error), in hook.In) bool {
	d, err := fn(in)
	if err != nil {
		return false
	}
	return d.Block || len(d.UpdatedInput) != 0
}

// capFor writes and returns a capability for sid, scoped to the given
// TempDir root (tests must call capfile.SetRoot(t.TempDir()) themselves so
// each test is isolated). taskID <= 0 means "no task bound" (nil TaskID).
func capFor(t *testing.T, sid, branch, worktree string, taskID int64) capfile.Capability {
	t.Helper()
	c := capfile.Capability{
		SID: sid, ProjectID: 1, Branch: branch, Worktree: worktree,
		ClaimSeq: 3, DeployLocks: []string{}, ExpiresAt: time.Now().Add(capfile.TTL),
	}
	if taskID > 0 {
		c.TaskID = &taskID
	}
	if err := capfile.Write(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// initGitRepo creates a fresh git repo in a t.TempDir() with the config
// needed to commit, on branch "main".
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "config", "user.name", "Test")
	return dir
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// commitFile writes name (relative to dir) with content, stages it and
// commits it -- a convenience for building up fixture repos.
func commitFile(t *testing.T, dir, name, content string) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", name)
	gitRun(t, dir, "commit", "-q", "-m", "add "+name)
}

// writeFile writes name (relative to dir) WITHOUT staging or committing --
// for building up an uncommitted (working-tree) diff.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stageFile(t *testing.T, dir, name string) {
	t.Helper()
	gitRun(t, dir, "add", name)
}

func hasGitleaks() bool {
	_, err := exec.LookPath("gitleaks")
	return err == nil
}
