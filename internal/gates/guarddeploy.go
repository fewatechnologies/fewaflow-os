package gates

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

// GuardDeploy fires on `Bash(deploy * | gh workflow run * | git push *)`. It
// is the ONE gate that fails closed when it cannot verify (spec §5.3) --
// that policy lives centrally in hook.Run for the daemon-unreachable case,
// but this gate also enforces it directly for a live daemon with a
// missing/expired capability, and for a diff it cannot compute.
//
// Two independent checks:
//  1. `git push` to a ref that .github/workflows deploys on push to --
//     blocked outright (a push bypasses code review by construction).
//  2. Any other deploy trigger touching a RED-tier path (spec §8.2) --
//     blocked. Approval wiring does not exist yet, so for now "without
//     approval" means RED always blocks; this is advisory (spec §0), not a
//     claim that the action is prevented.
func GuardDeploy(in hook.In) (hook.Decision, error) {
	if in.ToolName != "Bash" {
		return hook.Decision{}, nil
	}
	cmd, _ := in.ToolInput["command"].(string)
	fields := strings.Fields(strings.TrimSpace(cmd))
	if !looksLikeDeployCommand(fields, cmd) {
		return hook.Decision{}, nil
	}

	if _, ok := gitSubcommandIndex(fields, "push"); ok {
		branch, ok := pushDestinationBranch(fields, in.Cwd)
		if !ok {
			return hook.Decision{}, nil // cannot verify the destination -- allow
		}
		for _, protected := range protectedBranches(in.Cwd) {
			if branch == protected {
				return hook.Decision{Block: true, Reason: fmt.Sprintf(
					"`git push` to %q triggers a deploy (.github/workflows on.push.branches) -- pause for an explicit owner decision before this goes out (advisory, spec §0)",
					branch)}, nil
			}
		}
		return hook.Decision{}, nil
	}

	// A deploy needs a fence token to attribute it to. A missing/expired
	// capability means there is none -- refuse rather than guess. This is
	// the fail-closed exception: every other gate would allow here.
	if _, err := hook.ReadCapability(in.SessionID); err != nil {
		return hook.Decision{Block: true, Reason: "cannot verify deploy authorization: no live capability lease (fence token) for this session"}, nil
	}

	root, err := repoRoot(in.Cwd)
	if err != nil {
		return hook.Decision{Block: true, Reason: fmt.Sprintf("cannot resolve the repo being deployed from %s: %v", in.Cwd, err)}, nil
	}

	paths, err := changedPaths(root)
	if err != nil {
		return hook.Decision{Block: true, Reason: fmt.Sprintf("cannot compute the deploy diff: %v", err)}, nil
	}

	red := RedPaths(parseDeployScript(findDeployScript(root)))
	for _, p := range paths {
		if red.Match(p) {
			return hook.Decision{Block: true, Reason: fmt.Sprintf(
				"this deploy touches RED-tier path %q -- pause for an explicit owner decision before it goes out (advisory, spec §0; approval wiring not built yet, so RED always blocks for now)",
				p)}, nil
		}
	}
	return hook.Decision{}, nil
}

// deployInvocation matches a command that actually TRIGGERS a deploy, as an
// executed token — not the word "deploy" appearing inside an echo/notify/grep
// string. Matching the bare substring caused 249 false positives against the
// real corpus (`echo "deploy-grade"`, `notify-send "...deploy..."`,
// `grep deploy.yml`, `curl .../deployed`). The harm asymmetry still favours
// over-inclusion for genuine deploy verbs, but a log line about a health-check
// curl is pure noise that erodes trust in the gate.
var deployInvocation = regexp.MustCompile(
	`(^|&&|\|\||;|\||\n)\s*(sudo\s+)?(bash\s+|sh\s+)?([^\s'"]*/)?deploy\.sh\b` + // ./deploy.sh, bash deploy/deploy.sh
		`|\bmake\s+deploy\b` +
		`|\b(npm|yarn|pnpm)\s+run\s+deploy\b` +
		`|\bartisan\s+(migrate\s+--force|tenants:migrate)\b` + // forced prod migrations
		`|\bcap\s+\w+\s+deploy\b`) // capistrano

func looksLikeDeployCommand(fields []string, cmd string) bool {
	if _, ok := gitSubcommandIndex(fields, "push"); ok {
		return true
	}
	for i, f := range fields {
		if f == "gh" && i+2 < len(fields) && fields[i+1] == "workflow" && fields[i+2] == "run" {
			return true
		}
	}
	return deployInvocation.MatchString(cmd)
}

// findDeployScript looks for a deploy script in the handful of conventional
// locations. Best-effort: if none is found, parseDeployScript("") is a no-op
// and RedPaths falls back to the static list alone.
func findDeployScript(root string) string {
	for _, c := range []string{
		filepath.Join(root, "deploy.sh"),
		filepath.Join(root, "deploy", "deploy.sh"),
		filepath.Join(root, "bin", "deploy.sh"),
	} {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// changedPaths is the union of (a) everything uncommitted in the working
// tree (staged, unstaged, untracked) and (b) everything committed on this
// branch but not yet on its upstream, if one is configured. (b) is
// best-effort and silently skipped when there is no upstream -- a fresh
// branch with no tracking remote is common and must not turn into an error
// here.
func changedPaths(root string) ([]string, error) {
	set := map[string]bool{}

	statusOut, err := runGit(root, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("git status: %w", err)
	}
	for _, line := range strings.Split(statusOut, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if arrow := strings.Index(p, " -> "); arrow >= 0 { // a rename: "old -> new"
			p = p[arrow+4:]
		}
		p = strings.Trim(p, `"`)
		if p != "" {
			set[p] = true
		}
	}

	if upstream, err := runGit(root, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); err == nil && strings.TrimSpace(upstream) != "" {
		if diffOut, err := runGit(root, "diff", "--name-only", "@{u}...HEAD"); err == nil {
			for _, p := range strings.Split(diffOut, "\n") {
				if p = strings.TrimSpace(p); p != "" {
					set[p] = true
				}
			}
		}
	}

	paths := make([]string, 0, len(set))
	for p := range set {
		paths = append(paths, p)
	}
	return paths, nil
}
