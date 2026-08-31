// Package worktree owns the lifecycle of a linked git worktree: creating
// one, retiring one, and reconciling the `worktrees` table against reality.
//
// THE CORE RULE (spec §12.3, plan Task 14): `git worktree add` and a SQLite
// commit cannot be made atomic -- there is no cross-system transaction that
// spans a filesystem mutation and a database write. So this package always
// writes the INTENT first:
//
//  1. mkdir an empty directory (so it has a real (dev,ino) to record)
//  2. INSERT the worktrees row, state='creating'
//  3. run `git worktree add`
//  4. UPDATE the row to state='ready' only once git has actually succeeded
//
// If the process dies between steps 2 and 3, the result is an ORPHAN ROW:
// a 'creating' row pointing at an empty directory that git never touched.
// That is harmless, reconcilable and VISIBLE -- Reconcile finds it on the
// next `fw doctor` pass and deletes it.
//
// The alternative ordering (create the tree, then record it) fails
// differently and much worse: a crash after step 3 but before the row
// exists leaves a real, populated worktree with NO row. guard-worktree
// (internal/gates) looks a write's target path up, finds no row, finds no
// owner, and ALLOWS -- an unregistered worktree is a free-for-all, and
// nothing on the dashboard even shows it exists. Row-first trades a cheap,
// visible, self-healing failure mode for an invisible, dangerous one.
package worktree

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// Worktree lifecycle states. Mirrors the CHECK-free `state` column comment
// in internal/store/migrations/001_init.sql: creating | ready | salvage.
const (
	StateCreating = "creating"
	StateReady    = "ready"
	StateSalvage  = "salvage"
)

// Row mirrors one row of the `worktrees` table
// (path PK, dev, ino, project_id, task_id, sid, state, created_at;
// UNIQUE(dev,ino)).
type Row struct {
	Path      string
	Dev       uint64
	Ino       uint64
	ProjectID int64
	TaskID    *int64 // nil when the worktree isn't (yet, or any longer) bound to a task
	SID       string // "" when unbound
	State     string
	CreatedAt int64
}

// Add registers the INTENT to create a worktree and then creates it,
// row-first (see package doc). repoDir is any existing working directory of
// the target repo -- `git worktree add` is run with repoDir as its cwd.
// path is the target worktree directory and MUST NOT already exist. branch
// is created fresh at HEAD (`git worktree add -b`), which is the normal
// case: a brand new task gets a brand new branch named `fw/<task>/<slug>`
// per spec §7. Adopt (salvage.go) is the other caller of the lower-level
// add helper, and it checks out an EXISTING branch instead -- a retried
// task continues its own history, it does not start a second one.
//
// Add also rejects a path that would NEST with an already-registered
// worktree in the same project (see rejectNested): `git clean -fdx` run in
// an outer tree deletes an inner tree's untracked work with no warning, so
// nesting is refused outright rather than merely discouraged.
func Add(s *store.Store, projectID int64, taskID *int64, sid, repoDir, path, branch string) (Row, error) {
	return add(s, projectID, taskID, sid, repoDir, path, branch, true)
}

// add is the shared implementation behind Add (always a new branch) and
// Adopt (always an existing one).
func add(s *store.Store, projectID int64, taskID *int64, sid, repoDir, path, branch string, newBranch bool) (Row, error) {
	clean, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return Row{}, fmt.Errorf("worktree.Add: %w", err)
	}
	if err := rejectNested(s, projectID, clean); err != nil {
		return Row{}, err
	}

	// Step 1: mkdir an EMPTY directory. `git worktree add` accepts an
	// already-existing empty directory as its target (verified: git does
	// not require the path to be absent, only empty) -- this is what lets
	// us get a real (dev,ino) to record in step 2, BEFORE git ever runs.
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return Row{}, fmt.Errorf("worktree.Add: mkdir parent: %w", err)
	}
	if err := os.Mkdir(clean, 0o755); err != nil {
		return Row{}, fmt.Errorf("worktree.Add: mkdir %s: %w", clean, err)
	}

	dev, ino, canonical, err := gitid.Identify(clean)
	if err != nil {
		os.Remove(clean) // best-effort: the row was never written, nothing to reconcile
		return Row{}, fmt.Errorf("worktree.Add: identify %s: %w", clean, err)
	}

	row := Row{
		Path: canonical, Dev: dev, Ino: ino, ProjectID: projectID,
		TaskID: taskID, SID: sid, State: StateCreating,
	}

	// Step 2: the row is the INTENT. Written before git ever runs.
	if err := insertRow(s, row); err != nil {
		os.Remove(clean)
		return Row{}, fmt.Errorf("worktree.Add: insert row: %w", err)
	}

	// Step 3: the actual tree. If this fails -- or the process dies right
	// here -- the row is left in 'creating' state pointing at an empty (or
	// partially populated) directory. That is an orphan INTENT, not an
	// orphan TREE: Reconcile finds and removes it. If we're still running
	// (a normal git error, not a crash), clean up immediately rather than
	// waiting for the next doctor pass.
	if err := gitWorktreeAdd(repoDir, canonical, branch, newBranch); err != nil {
		deleteRow(s, canonical)
		os.Remove(clean)
		return Row{}, fmt.Errorf("worktree.Add: git worktree add: %w", err)
	}

	// Step 4: ready only after git has actually succeeded.
	if err := setState(s, canonical, StateReady); err != nil {
		return Row{}, fmt.Errorf("worktree.Add: mark ready: %w", err)
	}
	row.State = StateReady
	return row, nil
}

// Remove retires a worktree: best-effort `git worktree remove --force`
// against repoDir, then deletes the row regardless of whether the git step
// found anything to remove (a row whose tree is already gone is exactly
// what Remove exists to clean up). Remove does NOT salvage -- call Salvage
// first if the tree might hold uncommitted work that must survive.
func Remove(s *store.Store, repoDir, path string) error {
	clean := filepath.Clean(path)
	// Best-effort: if the tree is already gone (manually deleted, or a
	// prior Remove died after the git step but before the row delete),
	// there is nothing for git to remove, and that is not itself an error.
	_ = gitWorktreeRemove(repoDir, clean)
	if err := os.RemoveAll(clean); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("worktree.Remove: rmdir %s: %w", clean, err)
	}
	return deleteRow(s, clean)
}

// rejectNested guards against path nesting inside, or containing, another
// REGISTERED worktree of the same project. `git clean -fdx` (or a careless
// `rm -rf`) run in an outer tree silently destroys an inner tree's
// untracked work -- there is no warning, so this is refused outright
// (plan Task 14: TestNestedWorktreeRegistrationIsRejected).
func rejectNested(s *store.Store, projectID int64, path string) error {
	existing, err := listPaths(s, projectID)
	if err != nil {
		return fmt.Errorf("worktree.Add: check nesting: %w", err)
	}
	for _, p := range existing {
		ep := filepath.Clean(p)
		if ep == path || isAncestor(ep, path) || isAncestor(path, ep) {
			return fmt.Errorf("worktree.Add: %q would nest with existing worktree %q -- refused (git clean -fdx in one would destroy the other's untracked work)", path, ep)
		}
	}
	return nil
}

// isAncestor reports whether root is a path-component ancestor of p (NOT
// equal to it -- callers check equality separately). A plain string prefix
// is not enough: "/wt" must not match "/wt-2".
func isAncestor(root, p string) bool {
	sep := string(filepath.Separator)
	return strings.HasPrefix(p, strings.TrimSuffix(root, sep)+sep)
}

// --- git worktree plumbing -------------------------------------------------

// runGit runs git in dir and returns trimmed combined output. Every git
// invocation in this package is deliberately `worktree add|remove|list` or
// (in salvage.go) a status/commit sequence on the LOW-FREQUENCY reaper
// path, never the per-hook fast path -- so, unlike internal/gitid's
// TrackedBlobs-not-status rule, using `git status` here is fine. See
// salvage.go.
func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s (in %s): %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// gitWorktreeAdd runs `git worktree add <path> [-b <branch>|<branch>]` from
// repoDir. path is expected to already exist as an empty directory (see
// add's step 1) -- git accepts that.
func gitWorktreeAdd(repoDir, path, branch string, newBranch bool) error {
	args := []string{"worktree", "add", path}
	if newBranch {
		args = append(args, "-b", branch)
	} else {
		args = append(args, branch)
	}
	_, err := runGit(repoDir, args...)
	return err
}

func gitWorktreeRemove(repoDir, path string) error {
	_, err := runGit(repoDir, "worktree", "remove", "--force", path)
	return err
}

// gitWorktreeList returns the set of linked worktree paths currently known
// to git for repoDir, EXCLUDING the main working tree (repoDir itself,
// canonicalized) -- that one is not a linked worktree this package manages.
func gitWorktreeList(repoDir string) (map[string]bool, error) {
	out, err := runGit(repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	_, _, mainCanonical, err := gitid.Identify(repoDir)
	if err != nil {
		mainCanonical = filepath.Clean(repoDir)
	}

	set := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			p = filepath.Clean(p)
			if p == mainCanonical {
				continue
			}
			set[p] = true
		}
	}
	return set, nil
}

// --- store access ------------------------------------------------------

func insertRow(s *store.Store, r Row) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO worktrees(path, dev, ino, project_id, task_id, sid, state) VALUES(?,?,?,?,?,?,?)`,
			r.Path, r.Dev, r.Ino, r.ProjectID, nullableInt64(r.TaskID), nullableString(r.SID), r.State,
		)
		return err
	})
}

func setState(s *store.Store, path, state string) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE worktrees SET state=? WHERE path=?`, state, path)
		return err
	})
}

func deleteRow(s *store.Store, path string) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM worktrees WHERE path=?`, path)
		return err
	})
}

func listPaths(s *store.Store, projectID int64) ([]string, error) {
	var paths []string
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT path FROM worktrees WHERE project_id=?`, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			paths = append(paths, p)
		}
		return rows.Err()
	})
	return paths, err
}

// Get returns the row for path, or (Row{}, sql.ErrNoRows) if none exists.
func Get(s *store.Store, path string) (Row, error) {
	clean := filepath.Clean(path)
	var r Row
	err := s.Read(func(db *sql.DB) error {
		var taskID sql.NullInt64
		var sid sql.NullString
		err := db.QueryRow(
			`SELECT path, dev, ino, project_id, task_id, sid, state, created_at FROM worktrees WHERE path=?`, clean,
		).Scan(&r.Path, &r.Dev, &r.Ino, &r.ProjectID, &taskID, &sid, &r.State, &r.CreatedAt)
		if err != nil {
			return err
		}
		if taskID.Valid {
			v := taskID.Int64
			r.TaskID = &v
		}
		r.SID = sid.String
		return nil
	})
	return r, err
}

// ListByTask returns every worktree row ever created for taskID, oldest
// first -- the full attempt history, including retired ('salvage') rows.
// Used by Adopt to find the most recent attempt and to number the next one.
func ListByTask(s *store.Store, taskID int64) ([]Row, error) {
	var out []Row
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(
			`SELECT path, dev, ino, project_id, task_id, sid, state, created_at
			   FROM worktrees WHERE task_id=? ORDER BY created_at ASC`, taskID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Row
			var tid sql.NullInt64
			var sid sql.NullString
			if err := rows.Scan(&r.Path, &r.Dev, &r.Ino, &r.ProjectID, &tid, &sid, &r.State, &r.CreatedAt); err != nil {
				return err
			}
			if tid.Valid {
				v := tid.Int64
				r.TaskID = &v
			}
			r.SID = sid.String
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
