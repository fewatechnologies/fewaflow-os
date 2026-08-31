package gates

import (
	"fmt"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

// GuardGit fires on `Bash(git *)` (the hooks.json `if:` filter keeps it from
// spawning on anything else). It catches, in order:
//
//  1. `git worktree add` run directly -- invisible to fw's ownership
//     tracking unless it goes through `fw worktree add`.
//  2. `git add -A|--all|.|:/ ` (rewritten to explicit paths) / `git add -f`
//     and secret-looking paths (blocked) -- delegated to hook.StatelessGit so
//     the daemon-down degraded path and this registered gate agree byte for
//     byte on the same rule.
//  3. `git push` to a ref that a GitHub Actions workflow deploys on push to
//     (parsed out of .github/workflows/*.yml, never hand-maintained).
//  4. `git commit` on a branch other than the session's capability.Branch,
//     and -- on the correct branch -- a trailer injection so the ledger is
//     reconstructible from `git log --all` alone even if SQLite is lost.
//
// This is a SIEVE, not a boundary (spec §5.1): `git commit -a` inside a
// Makefile target, or a shell alias, is invisible to string matching, and
// that is understood and accepted. It catches the honest 80%.
func GuardGit(in hook.In) (hook.Decision, error) {
	if in.ToolName != "Bash" {
		return hook.Decision{}, nil
	}
	cmd, _ := in.ToolInput["command"].(string)
	fields := strings.Fields(strings.TrimSpace(cmd))
	if !containsGit(fields) {
		return hook.Decision{}, nil // not a git command at all -- ignore
	}

	if hasGitWorktreeAdd(fields) {
		return hook.Decision{Block: true, Reason: "`git worktree add` bypasses fw's worktree tracking (identity, ownership, liveness) -- use `fw worktree add` instead"}, nil
	}

	// add -A/--all/./ :/ -> rewritten to explicit paths; add -f <path> and a
	// secret-looking path -> blocked. Same rule the daemon-down degraded path
	// uses (internal/hook/stateless.go), so behavior does not depend on
	// whether this registered gate or the stateless fallback answered.
	if d := hook.StatelessGit(cmd); d.Block || len(d.UpdatedInput) != 0 {
		return d, nil
	}

	if _, ok := gitSubcommandIndex(fields, "push"); ok {
		return guardGitPush(fields, in.Cwd)
	}

	if _, ok := gitSubcommandIndex(fields, "commit"); ok {
		return guardGitCommit(fields, in)
	}

	return hook.Decision{}, nil
}

func guardGitPush(fields []string, cwd string) (hook.Decision, error) {
	branch, ok := pushDestinationBranch(fields, cwd)
	if !ok {
		return hook.Decision{}, nil // cannot verify the destination -- allow
	}
	for _, protected := range protectedBranches(cwd) {
		if branch == protected {
			return hook.Decision{Block: true, Reason: fmt.Sprintf(
				"`git push` targets %q, which .github/workflows deploys on push to -- this skips code review; push a branch and open a PR instead",
				branch)}, nil
		}
	}
	return hook.Decision{}, nil
}

func guardGitCommit(fields []string, in hook.In) (hook.Decision, error) {
	cap, err := hook.ReadCapability(in.SessionID)
	if err != nil {
		// No live capability (missing or expired) -- cannot verify the
		// expected branch. This is guard-git, not guard-deploy: when state
		// cannot be verified, allow (spec §5.3).
		return hook.Decision{}, nil
	}

	if cap.Branch != "" {
		branch, err := gitid.Branch(in.Cwd)
		if err == nil && branch != "" && branch != cap.Branch {
			return hook.Decision{Block: true, Reason: fmt.Sprintf(
				"committing on %q but this session is bound to %q -- looks like an accidental cross-branch commit",
				branch, cap.Branch)}, nil
		}
	}

	if rewritten, ok := injectTrailers(fields, in.SessionID, cap); ok {
		return hook.Decision{UpdatedInput: map[string]any{"command": rewritten}}, nil
	}
	return hook.Decision{}, nil
}

// injectTrailers appends Fewaflow-Task/Fewaflow-Session/Fewaflow-Fence
// trailers to a `git commit` command via `--trailer`, which is appended to
// the END of the command string -- so it works regardless of however the
// agent already quoted its own -m message. Trailers make the ledger
// reconstructible from `git log --all` alone, independent of the SQLite
// projection (plan Task 8, spec §5.5).
func injectTrailers(fields []string, sid string, cap capfile.Capability) (string, bool) {
	full := strings.Join(fields, " ")
	if strings.Contains(full, "Fewaflow-Session") {
		return "", false // already injected -- do not double up on a retried call
	}

	var trailers []string
	if cap.TaskID != nil {
		trailers = append(trailers, fmt.Sprintf(`--trailer "Fewaflow-Task: %d"`, *cap.TaskID))
	}
	session := sid
	if session == "" {
		session = cap.SID
	}
	if session != "" {
		trailers = append(trailers, fmt.Sprintf(`--trailer "Fewaflow-Session: %s"`, session))
	}
	trailers = append(trailers, fmt.Sprintf(`--trailer "Fewaflow-Fence: %d"`, cap.ClaimSeq))

	if len(trailers) == 0 {
		return "", false
	}
	return full + " " + strings.Join(trailers, " "), true
}
