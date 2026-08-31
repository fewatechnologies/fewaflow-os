package gates

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

// secretPathGlobs match staged paths that almost certainly should never be
// committed. This is the fast, content-free catch; the real scan is
// gitleaksStagedFinding below. Deliberately narrow -- entropy-style checks
// flag every composer.lock, every lockfile and every UUID fixture, and the
// first false positive is how a gate dies (spec §5.4).
var secretPathGlobs = []string{"*.pem", "*service-account*.json", "*adminsdk*.json"}

// GuardSecret only fires on `git commit`. PreToolUse runs BEFORE the command
// executes, so at `git add` nothing is staged yet -- there is no index to
// scan (v1's scanner scanned an empty index and called it coverage). The
// path-glob catch in guard-git's stateless path already covers the obvious
// add-time case; guard-secret's job starts at commit time, when
// `git diff --cached` finally reflects something real.
func GuardSecret(in hook.In) (hook.Decision, error) {
	if in.ToolName != "Bash" {
		return hook.Decision{}, nil
	}
	cmd, _ := in.ToolInput["command"].(string)
	if !isGitCommit(cmd) {
		return hook.Decision{}, nil
	}

	if staged, err := stagedFiles(in.Cwd); err == nil {
		for _, f := range staged {
			if looksLikeSecretPath(f) {
				return hook.Decision{Block: true, Reason: fmt.Sprintf(
					"%q is staged and matches a known secret path (.env, *.pem, *service-account*.json, *adminsdk*.json) -- unstage it before committing",
					f)}, nil
			}
		}
	}

	finding, err := gitleaksStagedFinding(in.Cwd)
	if err != nil {
		// gitleaks unavailable, or failed for a reason other than "leaks
		// found" -- guard-secret is not guard-deploy, so this is a sieve gap,
		// not a boundary breach (spec §5.1). Let it through.
		return hook.Decision{}, nil
	}
	if finding {
		return hook.Decision{Block: true, Reason: "gitleaks found a likely secret in the staged diff -- run `gitleaks git --staged` to review it before committing"}, nil
	}
	return hook.Decision{}, nil
}

func isGitCommit(cmd string) bool {
	fields := strings.Fields(strings.TrimSpace(cmd))
	_, ok := gitSubcommandIndex(fields, "commit")
	return ok
}

func stagedFiles(cwd string) ([]string, error) {
	out, err := runGit(cwd, "diff", "--cached", "--name-only")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return files, nil
}

func looksLikeSecretPath(p string) bool {
	base := filepath.Base(p)
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	for _, g := range secretPathGlobs {
		if ok, _ := filepath.Match(g, base); ok {
			return true
		}
	}
	return false
}

// gitleaksStagedFinding shells out to `gitleaks git --staged` in cwd. NOTE:
// the plan text says `gitleaks protect --staged`, which was gitleaks v7
// syntax; the v8.21.2 binary installed in this environment (verified at
// /usr/local/bin/gitleaks) renamed that to `gitleaks git --staged [path]` --
// `gitleaks protect` is not a subcommand in v8. Confirmed empirically:
// exit 0 = no leaks, exit 1 = leaks found (gitleaks's own convention),
// anything else = a real failure to run the scan.
func gitleaksStagedFinding(cwd string) (bool, error) {
	if _, err := exec.LookPath("gitleaks"); err != nil {
		return false, fmt.Errorf("gitleaks not found on PATH: %w", err)
	}

	cmd := exec.Command("gitleaks", "git", "--staged", "--no-banner", cwd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return false, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if exitErr.ExitCode() == 1 {
			return true, nil // gitleaks' own "leak found" signal
		}
		return false, fmt.Errorf("gitleaks exited %d: %s", exitErr.ExitCode(), stderr.String())
	}
	return false, err
}
