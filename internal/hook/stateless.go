package hook

import (
	"fmt"
	"path/filepath"
	"strings"
)

// addAllArgs are the arguments to `git add`/`git stage` that stage
// EVERYTHING indiscriminately -- the honest-mistake commit this stateless
// path exists to catch even when the daemon is down.
var addAllArgs = map[string]bool{
	"-A": true, "--all": true, ".": true, ":/": true,
}

// secretGlobs match paths that almost certainly should never be staged.
// Command-string matching is a sieve, not a boundary (spec §5.1) -- this
// catches the honest 80%, not a determined bypass.
var secretGlobs = []string{"*.pem", "*service-account*.json", "*adminsdk*.json"}

// StatelessGit runs the DB-free git safety checks: no daemon, no capability
// file, no SQLite. These are the highest-value gate checks per spec §5.3 --
// only branch-verify and worktree-ownership need DB state, so this path alone
// delivers most of guard-git's value at zero dependency, which is exactly
// what must still run when the daemon is unreachable.
func StatelessGit(command string) Decision {
	fields := strings.Fields(strings.TrimSpace(command))

	if d, ok := catchAddAll(fields); ok {
		return d
	}
	if d, ok := catchForceAdd(fields); ok {
		return d
	}
	if d, ok := catchSecretAdd(fields); ok {
		return d
	}
	return Decision{}
}

// gitAddIndex returns the index of the "add"/"stage" token immediately after
// a "git" token, or -1. Command strings are scanned rather than anchored at
// position 0 so a compound command (`cd x && git add -A`) is still caught.
func gitAddIndex(fields []string) (subIdx int, sub string, ok bool) {
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] != "git" {
			continue
		}
		if fields[i+1] == "add" || fields[i+1] == "stage" {
			return i + 1, fields[i+1], true
		}
	}
	return 0, "", false
}

// catchAddAll catches `git add -A|--all|.|:/ ` and `git stage -A`. Rewrite,
// don't refuse: prefer UpdatedInput over Block wherever possible -- silently
// correcting `git add -A` to a hunk-by-hunk review is strictly better UX than
// blocking it, and it cannot train the owner to reach for `fw panic`.
func catchAddAll(fields []string) (Decision, bool) {
	subIdx, sub, ok := gitAddIndex(fields)
	if !ok {
		return Decision{}, false
	}
	for j := subIdx + 1; j < len(fields); j++ {
		if !addAllArgs[fields[j]] {
			continue
		}
		rewritten := make([]string, 0, len(fields))
		rewritten = append(rewritten, fields[:j]...)
		rewritten = append(rewritten, "-p")
		rewritten = append(rewritten, fields[j+1:]...)
		return Decision{
			Block: true,
			Reason: fmt.Sprintf(
				"`git %s %s` stages everything indiscriminately; use explicit paths or `git %s -p` to review each hunk",
				sub, fields[j], sub),
			UpdatedInput: map[string]any{"command": strings.Join(rewritten, " ")},
		}, true
	}
	return Decision{}, false
}

// catchForceAdd catches `git add -f <path>`. -f bypasses .gitignore, which is
// exactly how a file that IS gitignored (a real .env, a downloaded
// service-account key) gets staged by accident. We cannot safely rewrite this
// one -- forcing a specific path might be entirely intentional -- so it is a
// clear-reason block rather than a silent rewrite.
func catchForceAdd(fields []string) (Decision, bool) {
	subIdx, sub, ok := gitAddIndex(fields)
	if !ok {
		return Decision{}, false
	}
	for j := subIdx + 1; j < len(fields); j++ {
		if fields[j] == "-f" || fields[j] == "--force" {
			return Decision{
				Block: true,
				Reason: fmt.Sprintf(
					"`git %s -f` bypasses .gitignore -- verify the path is not a secret (.env, *.pem, service-account json) before forcing it in",
					sub),
			}, true
		}
	}
	return Decision{}, false
}

// catchSecretAdd blocks `git add <path>` when the path looks like a secret.
// This is a path-glob check only -- content scanning of the actual staged
// diff happens at commit time (guard-secret, Task 9), because PreToolUse
// fires before `git add` runs and there is nothing staged yet to scan.
func catchSecretAdd(fields []string) (Decision, bool) {
	subIdx, sub, ok := gitAddIndex(fields)
	if !ok {
		return Decision{}, false
	}
	for j := subIdx + 1; j < len(fields); j++ {
		tok := fields[j]
		if strings.HasPrefix(tok, "-") {
			continue // a flag, not a path
		}
		base := filepath.Base(tok)
		if isSecretPath(base) {
			return Decision{
				Block: true,
				Reason: fmt.Sprintf(
					"`git %s %s` looks like a secret path -- refusing to stage it", sub, tok),
			}, true
		}
	}
	return Decision{}, false
}

func isSecretPath(base string) bool {
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	for _, g := range secretGlobs {
		if ok, _ := filepath.Match(g, base); ok {
			return true
		}
	}
	return false
}
