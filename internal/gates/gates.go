// Package gates implements the four FewaFlow safety-net gates: guard-git,
// guard-secret, guard-worktree and guard-deploy. Spec §5.1 is load-bearing
// for everything in this package: these gates catch accidents -- the honest
// 80% -- not a determined adversary. Command-string matching and best-effort
// path parsing are SIEVES, not boundaries, and that is understood and
// accepted. The words "impossible" and "unrepresentable" must never appear
// in this package's comments, errors or docs (spec §0).
//
// Every gate function returns a RAW hook.Decision -- Block or allow, purely
// on the merits. Shadow-vs-enforce mode is decided centrally by hook.Run; a
// gate here must never try to second-guess that.
package gates

import "github.com/fewatechnologies/fewaflow-os/internal/hook"

func init() {
	hook.Register("guard-git", GuardGit)
	hook.Register("guard-secret", GuardSecret)
	hook.Register("guard-worktree", GuardWorktree)
	hook.Register("guard-deploy", GuardDeploy)
}
