package gates

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
)

// runGit is the one place in this package that shells out to git for state
// gates need (staged files, current branch already lives in gitid). Errors
// are returned, never swallowed -- callers decide fail-open vs fail-closed
// per gate, per spec §5.3.
func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// repoRoot resolves the MAIN repo root (not cwd, not the worktree) the same
// way gitid.CommonDir does it -- via --git-common-dir -- so it is correct
// even when called from inside a linked worktree.
func repoRoot(cwd string) (string, error) {
	commonDir, err := gitid.CommonDir(cwd)
	if err != nil {
		return "", err
	}
	return filepath.Dir(commonDir), nil
}

// containsGit reports whether the tokenized command mentions git at all. It
// must run before any of the more specific checks below -- guard-git and
// guard-secret must both be silent no-ops on ordinary non-git Bash, which is
// the overwhelming majority of tool calls and exactly what the hooks.json
// `if:` filter is meant to cut out before a gate even spawns.
func containsGit(fields []string) bool {
	for _, f := range fields {
		if f == "git" {
			return true
		}
	}
	return false
}

// gitSubcommandIndex returns the field index of `sub` immediately following
// a "git" token, so a compound command (`cd x && git commit -m y`) is still
// caught. This is a SIEVE: `git commit -a` hidden inside a Makefile target,
// or a shell alias, is invisible to it, and that is understood (spec §5.1) --
// it catches the honest 80%, not a determined bypass.
func gitSubcommandIndex(fields []string, sub string) (int, bool) {
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "git" && fields[i+1] == sub {
			return i + 1, true
		}
	}
	return 0, false
}

// hasGitWorktreeAdd reports a literal `git worktree add` anywhere in the
// command. A worktree created this way is invisible to fw's ownership
// tracking (internal/gitid identity, capability files) unless it goes
// through `fw worktree add`, so this check is not opt-in -- it fires on the
// raw git subcommand regardless of capability state.
func hasGitWorktreeAdd(fields []string) bool {
	for i := 0; i+2 < len(fields); i++ {
		if fields[i] == "git" && fields[i+1] == "worktree" && fields[i+2] == "add" {
			return true
		}
	}
	return false
}

// pushDestinationBranch returns the branch a `git push` targets, best-effort.
// Handles the common shapes: `git push`, `git push origin`,
// `git push origin main`, `git push origin HEAD:production`,
// `git push -u origin HEAD`. Anything more exotic (multiple refspecs, a
// pushurl override, a remote helper) is out of scope for a sieve.
func pushDestinationBranch(fields []string, cwd string) (string, bool) {
	idx, ok := gitSubcommandIndex(fields, "push")
	if !ok {
		return "", false
	}

	var positional []string
	for _, f := range fields[idx+1:] {
		if strings.HasPrefix(f, "-") {
			continue // a flag (-u, --force, ...), not a remote/refspec
		}
		positional = append(positional, f)
	}

	var refspec string
	if len(positional) >= 2 {
		refspec = positional[1] // `git push <remote> <refspec>`
	}

	branch := refspec
	if i := strings.Index(branch, ":"); i >= 0 {
		branch = branch[i+1:] // `HEAD:production` -> `production`
	}

	if branch == "" || branch == "HEAD" {
		b, err := gitid.Branch(cwd)
		if err != nil || b == "" {
			return "", false // cannot verify -> caller must not assume a destination
		}
		return b, true
	}
	return branch, true
}

// protectedBranches parses `.github/workflows/*.yml|.yaml` in the repo root
// for `on.push.branches`. This is deliberately NOT hand-maintained: the file
// that DEFINES the deploy trigger is the one source of truth, so a workflow
// added next month is picked up automatically instead of drifting out of
// sync with a hardcoded list (spec §5.5, §8.2).
func protectedBranches(cwd string) []string {
	root, err := repoRoot(cwd)
	if err != nil {
		return nil
	}
	dir := filepath.Join(root, ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for _, br := range parsePushBranches(string(b)) {
			if !seen[br] {
				seen[br] = true
				out = append(out, br)
			}
		}
	}
	return out
}

// parsePushBranches extracts `on: / push: / branches:` from a GitHub Actions
// workflow file. This is NOT a YAML parser -- it is a small indentation-aware
// line scanner tuned to the one shape that matters here (a `[a, b]` inline
// list or a `- branch` block list). Best-effort, documented as such: an
// unusual workflow shape (YAML anchors, a `push: {branches: [...]}` flow
// mapping) is out of scope for a sieve.
func parsePushBranches(content string) []string {
	var out []string
	onIndent, pushIndent, branchesIndent := -1, -1, -1
	inBranchList := false

	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))

		if inBranchList {
			if strings.HasPrefix(trimmed, "- ") && indent > branchesIndent {
				out = append(out, unquote(trimmed[2:]))
				continue
			}
			inBranchList = false // this line starts something else; fall through
		}

		if onIndent >= 0 && indent <= onIndent && trimmed != "on:" {
			onIndent, pushIndent = -1, -1 // left the `on:` block
		}
		if pushIndent >= 0 && indent <= pushIndent {
			pushIndent = -1 // left the `push:` block
		}

		switch {
		case trimmed == "on:":
			onIndent = indent
		case onIndent >= 0 && indent > onIndent && (trimmed == "push:" || strings.HasPrefix(trimmed, "push:")):
			pushIndent = indent
		case pushIndent >= 0 && indent > pushIndent && strings.HasPrefix(trimmed, "branches:"):
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "branches:"))
			switch {
			case strings.HasPrefix(rest, "["):
				rest = strings.Trim(rest, "[]")
				for _, part := range strings.Split(rest, ",") {
					if part = strings.TrimSpace(part); part != "" {
						out = append(out, unquote(part))
					}
				}
			case rest == "":
				branchesIndent = indent
				inBranchList = true
			}
		}
	}
	return out
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}
