package gitid

import (
	"os/exec"
	"path/filepath"
	"strings"
)

// CommonDir returns the MAIN repo's .git even when called from inside a linked
// worktree. This -- not cwd -- is the project's identity. cwd changes (Claude
// Code even emits a CwdChanged event), and a worktree of project A can live
// physically inside project B's tree.
func CommonDir(dir string) (string, error) {
	out, err := run(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.Clean(out), nil
}

func Branch(dir string) (string, error) { return run(dir, "branch", "--show-current") }

// TrackedBlobs returns path -> blob SHA for every tracked file, in ~10ms.
// NEVER use `git status` on a hot path: measured at 618ms on a large repo.
func TrackedBlobs(dir string) (map[string]string, error) {
	out, err := run(dir, "ls-files", "-s")
	if err != nil {
		return nil, err
	}
	m := make(map[string]string, 4096)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		m[strings.Join(f[3:], " ")] = f[1]
	}
	return m, nil
}

func run(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
