package gates

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

var (
	redirectRe = regexp.MustCompile(`>>?\s*([^\s&|;<>]+)`)
	teeRe      = regexp.MustCompile(`\btee\b(?:\s+-a)?\s+([^\s&|;]+)`)
	pyOpenRe   = regexp.MustCompile(`open\(\s*['"]([^'"]+)['"]`)
)

// GuardWorktree fires on Edit/Write and on Bash writes (best-effort). It
// blocks a write that lands in a worktree owned by a DIFFERENT live session,
// or outside the session's own bound project root. Identity is always
// (dev,ino) via gitid.Identify, never a path string -- a symlinked path
// resolves to the same worktree (spec §4.1).
//
// If this session holds no live capability, ownership cannot be verified at
// all -- allow (this is guard-worktree, not guard-deploy; a false positive
// here is the 3am outage that gets the plugin deleted, spec §5.3).
func GuardWorktree(in hook.In) (hook.Decision, error) {
	targets := writeTargets(in)
	if len(targets) == 0 {
		return hook.Decision{}, nil
	}

	cap, err := hook.ReadCapability(in.SessionID)
	if err != nil {
		return hook.Decision{}, nil
	}

	boundRoot := cap.Worktree
	if boundRoot == "" {
		if root, err := repoRoot(in.Cwd); err == nil {
			boundRoot = root
		}
	}

	foreign := otherLiveWorktrees(in.SessionID)

	for _, raw := range targets {
		target := resolveAgainstCwd(raw, in.Cwd)

		if boundRoot != "" && pathIsUnder(target, boundRoot) {
			continue // inside the session's own space
		}

		for _, f := range foreign {
			if pathIsUnder(target, f) {
				return hook.Decision{Block: true, Reason: fmt.Sprintf(
					"%q resolves into a worktree owned by another LIVE session -- writing there risks clobbering their in-flight work",
					raw)}, nil
			}
		}

		if boundRoot != "" {
			return hook.Decision{Block: true, Reason: fmt.Sprintf(
				"%q is outside this session's bound project (%s)", raw, boundRoot)}, nil
		}
		// boundRoot could not be determined at all -- nothing to compare
		// against, allow rather than guess.
	}

	return hook.Decision{}, nil
}

// writeTargets returns the best-effort set of paths a tool call might write
// to. Edit/Write carry an explicit file_path -- exact. Bash is a SIEVE, not a
// boundary: python -c, tee, sh -c and heredocs all write files, and none of
// them are exhaustively parseable from a command string (spec §5.1). This
// catches a literal `>`/`>>` redirection, `tee`, or a Python `open(...)` call
// in the command -- the honest 80%, not a determined bypass.
func writeTargets(in hook.In) []string {
	switch in.ToolName {
	case "Edit", "Write":
		if p, ok := in.ToolInput["file_path"].(string); ok && p != "" {
			return []string{p}
		}
		return nil
	case "Bash":
		cmd, _ := in.ToolInput["command"].(string)
		if cmd == "" {
			return nil
		}
		var out []string
		for _, m := range redirectRe.FindAllStringSubmatch(cmd, -1) {
			if t := m[1]; t != "" && !strings.HasPrefix(t, "&") { // skip `2>&1` fd dups
				out = append(out, t)
			}
		}
		for _, m := range teeRe.FindAllStringSubmatch(cmd, -1) {
			out = append(out, m[1])
		}
		for _, m := range pyOpenRe.FindAllStringSubmatch(cmd, -1) {
			out = append(out, m[1])
		}
		return out
	default:
		return nil
	}
}

func resolveAgainstCwd(p, cwd string) string {
	if p == "" || filepath.IsAbs(p) || cwd == "" {
		return p
	}
	return filepath.Join(cwd, p)
}

// nearestExistingDir walks up from p until it finds a directory that exists
// on disk. A Write target usually does not exist yet -- there is nothing to
// stat -- so identity must be established from the nearest ancestor that
// does.
func nearestExistingDir(p string) string {
	dir := p
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		dir = filepath.Dir(dir)
	}
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

// pathIsUnder reports whether root appears anywhere in target's ancestor
// chain, compared by (dev,ino) -- never by path string, so a symlinked path
// collapses to the same identity (spec §4.1). This is the "nearest ancestor"
// resolution: a write to /wt/x/src/a.php belongs to /wt/x because /wt/x is
// an ancestor of a.php, not because the strings share a prefix.
func pathIsUnder(target, root string) bool {
	rd, ri, _, err := gitid.Identify(root)
	if err != nil {
		return false
	}
	dir := nearestExistingDir(target)
	for {
		if d, i, _, err := gitid.Identify(dir); err == nil && d == rd && i == ri {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// otherLiveWorktrees lists the bound worktree of every OTHER session with a
// currently-valid capability lease. A capability file is read directly off
// disk (no daemon RPC, no SQLite) -- gates never do either (spec §3.1). A
// session whose lease has expired is DEAD, and a dead session's tree is not
// off-limits (it gets salvaged) -- capfile.Read already returns ErrExpired
// for those, so they are simply skipped here.
func otherLiveWorktrees(selfSID string) []string {
	entries, err := os.ReadDir(capfile.LiveDir())
	if err != nil {
		return nil
	}
	var roots []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		sid := strings.TrimSuffix(e.Name(), ".json")
		if sid == selfSID {
			continue
		}
		c, err := capfile.Read(sid)
		if err != nil {
			continue // missing, corrupt or expired -- not a live foreign session
		}
		if c.Worktree != "" {
			roots = append(roots, c.Worktree)
		}
	}
	return roots
}
