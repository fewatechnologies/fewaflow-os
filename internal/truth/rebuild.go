package truth

// TODO(rebuild): Rebuild reconstructs the SQLite projection from the
// append-only truth logs and git. Per
// docs/superpowers/specs/2026-07-14-fewaflow-os-design.md §7: SQLite is a
// PROJECTION, not the truth, so DB corruption is a rebuild (`fw rebuild`),
// never a loss.
//
// Once internal/store exposes a stable write API this will:
//
//  1. Replay "ledger", "decisions", "rules", "deploys" (via Replay, in that
//     order) and apply each record into the store's matching tables.
//  2. Reconstruct tasks(id, branch, repo) from `git branch --list 'fw/*'` --
//     branch naming fw/<task_id>/<slug> encodes the task id, so this is free.
//  3. Reconstruct worktrees from `git worktree list --porcelain` for every
//     registered project (git worktree list is authoritative).
//
// internal/truth intentionally does NOT import internal/store here: that
// package has no stable API yet (Task 3 only covers internal/truth and must
// stay independently buildable/testable). Rebuild instead accepts a narrow
// Store interface; internal/store's concrete type is expected to satisfy it
// once its write API lands, with no import cycle back into internal/truth.

// Store is the minimal surface Rebuild needs from the projection database.
// The concrete methods will be filled in alongside internal/store's write
// API (Task 4+); for now this documents the shape callers should expect.
type Store interface {
	// ApplyLedger, ApplyDecision, ApplyRule, ApplyDeploy will each take one
	// decoded record (json.RawMessage from Replay) and upsert it into the
	// projection. SetTask/SetWorktree will do the same for the git-derived
	// reconstruction in steps 2-3 above.
}

// Rebuild reconstructs the SQLite projection (s) from the truth logs under
// root and from git (branches fw/*, worktrees) in repoDir. It is currently a
// stub -- see the package-level TODO above for the planned implementation.
func Rebuild(s Store, repoDir string) error {
	_ = s
	_ = repoDir
	// TODO: replay ledger/decisions/rules/deploys into s, then reconstruct
	// tasks and worktrees from git as described above.
	return nil
}
