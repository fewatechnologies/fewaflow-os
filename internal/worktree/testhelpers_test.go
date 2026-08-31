package worktree

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// seedProject inserts a minimal projects row and returns its id. worktrees
// rows reference project_id, so every test needs one.
func seedProject(t *testing.T, s *store.Store) int64 {
	t.Helper()
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`INSERT INTO projects(tag, root_path, root_dev, root_ino, name) VALUES(?,?,?,?,?)`,
			"t", "/p", 1, 1, "t",
		)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// seedTask inserts a minimal tasks row for projectID and returns its id.
func seedTask(t *testing.T, s *store.Store, projectID int64) int64 {
	t.Helper()
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`INSERT INTO tasks(project_id, title, status) VALUES(?,?,?)`,
			projectID, "t", "claimed",
		)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// initGitRepo creates a fresh git repo in a t.TempDir() with one commit on
// "main", ready to be the repoDir for `git worktree add`.
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "README.md")
	gitRun(t, dir, "commit", "-q", "-m", "init")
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

func rowState(t *testing.T, s *store.Store, path string) string {
	t.Helper()
	r, err := Get(s, path)
	if err != nil {
		t.Fatalf("Get(%s): %v", path, err)
	}
	return r.State
}

func rowExists(t *testing.T, s *store.Store, path string) bool {
	t.Helper()
	_, err := Get(s, path)
	if err == nil {
		return true
	}
	if err == sql.ErrNoRows {
		return false
	}
	t.Fatalf("Get(%s): %v", path, err)
	return false
}
