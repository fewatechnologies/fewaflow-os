package index

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// inoCounter hands out unique (root_dev, root_ino) pairs across seedRepo
// calls within a test process -- projects has UNIQUE(root_dev, root_ino),
// and a test may legitimately seed more than one project/repo.
var inoCounter int64

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// seedRepo inserts a minimal projects row and a repos row referencing it
// (repo_map.repo_id has a real foreign key onto repos(id), enforced --
// PRAGMA foreign_keys=ON in store.Open) and returns the repo's id.
func seedRepo(t *testing.T, s *store.Store, gcd string) int64 {
	t.Helper()
	var repoID int64
	n := atomic.AddInt64(&inoCounter, 1)
	err := s.Write(func(tx *sql.Tx) error {
		// Each seeded project needs a distinct (tag, root_dev, root_ino) — those
		// are UNIQUE in the schema, so a second seedRepo with identical values
		// would fail the constraint (this is the bug the constraint exists to catch).
		res, err := tx.Exec(
			`INSERT INTO projects(tag, root_path, root_dev, root_ino, name) VALUES(?,?,?,?,?)`,
			fmt.Sprintf("t%d", n), fmt.Sprintf("/p%d", n), n, n, "t",
		)
		if err != nil {
			return err
		}
		projectID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		res, err = tx.Exec(
			`INSERT INTO repos(project_id, git_common_dir, path, name) VALUES(?,?,?,?)`,
			projectID, gcd, gcd, "t",
		)
		if err != nil {
			return err
		}
		repoID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return repoID
}

// initGitRepo creates a fresh git repo in a t.TempDir() on branch "main".
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "config", "user.name", "Test")
	return dir
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (in %s): %v\n%s", args, dir, err, out)
	}
	return string(out)
}

// writeAndCommit writes name (relative to dir) with content, stages and
// commits it.
func writeAndCommit(t *testing.T, dir, name, content string) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", name)
	gitRun(t, dir, "commit", "-q", "-m", "commit "+name)
}

// writeUntracked writes name (relative to dir) WITHOUT staging or
// committing it -- an untracked file that `git ls-files -s` must not list.
func writeUntracked(dir, name, content string) error {
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o644)
}

// removeFromDiskOnly deletes name off disk WITHOUT `git rm` -- git's index
// (and therefore `git ls-files -s` / gitid.TrackedBlobs) still lists it,
// but there is nothing left to open and read.
func removeFromDiskOnly(dir, name string) error {
	return os.Remove(filepath.Join(dir, name))
}

func repoMapRowCount(t *testing.T, s *store.Store, repoID int64) int {
	t.Helper()
	var n int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM repo_map WHERE repo_id=?`, repoID).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
