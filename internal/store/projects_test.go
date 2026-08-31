package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// SessionStart re-fires on `/clear` (spec §12.1 blocker #5), so
// EnsureProject must be idempotent by (root_dev, root_ino): calling it
// twice for the same inode must return the same id, never a duplicate row,
// and the row it created must be provisional.
func TestEnsureProjectIdempotent(t *testing.T) {
	s := openTestStore(t)

	id1, err := EnsureProject(s, "/home/owner/Projects/notes-lab", 11, 22, "", "")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := EnsureProject(s, "/home/owner/Projects/notes-lab", 11, 22, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Fatalf("EnsureProject not idempotent: first call id=%d, second call id=%d", id1, id2)
	}

	var count int
	var provisional bool
	err = s.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT count(*) FROM projects WHERE root_dev=11 AND root_ino=22`).Scan(&count); err != nil {
			return err
		}
		return db.QueryRow(`SELECT provisional FROM projects WHERE id=?`, id1).Scan(&provisional)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("projects rows for (dev=11,ino=22) = %d, want exactly 1", count)
	}
	if !provisional {
		t.Fatal("a newly auto-registered project must be provisional")
	}
}

// tag is UNIQUE. Two distinct projects that would derive the same tag (e.g.
// same basename under two different parent directories) must not collide --
// the second gets a disambiguated tag instead of failing.
func TestEnsureProjectTagCollision(t *testing.T) {
	s := openTestStore(t)

	id1, err := EnsureProject(s, "/home/owner/Projects/commerce-platform/web", 1, 1, "web", "web")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := EnsureProject(s, "/home/owner/Projects/warehouse-suite/web", 2, 2, "web", "web")
	if err != nil {
		t.Fatalf("EnsureProject on tag collision should disambiguate, not error: %v", err)
	}
	if id1 == id2 {
		t.Fatal("two distinct (dev,ino) identities must not collapse to one project")
	}

	var tag1, tag2 string
	err = s.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT tag FROM projects WHERE id=?`, id1).Scan(&tag1); err != nil {
			return err
		}
		return db.QueryRow(`SELECT tag FROM projects WHERE id=?`, id2).Scan(&tag2)
	})
	if err != nil {
		t.Fatal(err)
	}
	if tag1 != "web" {
		t.Fatalf("first project's tag = %q, want %q (unchanged)", tag1, "web")
	}
	if tag2 == "web" {
		t.Fatal("second project's tag must be disambiguated, not the colliding \"web\"")
	}
	if tag2 != "web-2" {
		t.Fatalf("second project's tag = %q, want %q", tag2, "web-2")
	}
}

// ResolveProjectByCwd must find the registered project whose root_path is
// an ANCESTOR of cwd -- not an exact match, since a session usually runs
// deeper inside the project tree (e.g. inside a repo, or a repo's
// subdirectory) than the project's own root.
func TestResolveByCwdAncestor(t *testing.T) {
	s := openTestStore(t)

	outerID, err := EnsureProject(s, "/home/owner/Projects/warehouse-suite", 1, 1, "warehouse-suite", "warehouse-suite")
	if err != nil {
		t.Fatal(err)
	}
	// A sibling whose root_path merely shares a string prefix (not a real
	// path-component ancestor) must NOT match -- "/home/owner/Projects/fewa"
	// is not an ancestor of ".../warehouse-suite/web".
	if _, err := EnsureProject(s, "/home/owner/Projects/fewa", 2, 2, "fewa", "fewa"); err != nil {
		t.Fatal(err)
	}

	id, found, err := ResolveProjectByCwd(s, "/home/owner/Projects/warehouse-suite/web")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("expected a match: warehouse-suite's root_path is an ancestor of the cwd")
	}
	if id != outerID {
		t.Fatalf("resolved project id = %d, want %d (warehouse-suite, the true ancestor)", id, outerID)
	}

	// Exact match (cwd == root_path) must also resolve.
	id, found, err = ResolveProjectByCwd(s, "/home/owner/Projects/warehouse-suite")
	if err != nil {
		t.Fatal(err)
	}
	if !found || id != outerID {
		t.Fatalf("exact-match resolve: id=%d found=%v, want id=%d found=true", id, found, outerID)
	}

	// No registered project bounds this cwd at all.
	_, found, err = ResolveProjectByCwd(s, "/home/owner/Projects/unregistered")
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected no match for a cwd under no registered project root")
	}
}

// EnsureRepo upserts by git_common_dir. Idempotent for the same reason as
// EnsureProject: a repeated call for the same git_common_dir must return
// the existing repo's id, never insert a duplicate.
func TestEnsureRepoIdempotent(t *testing.T) {
	s := openTestStore(t)

	projectID, err := EnsureProject(s, "/home/owner/Projects/warehouse-suite", 1, 1, "warehouse-suite", "warehouse-suite")
	if err != nil {
		t.Fatal(err)
	}

	gcd := "/home/owner/Projects/warehouse-suite/web/.git"
	id1, err := EnsureRepo(s, projectID, gcd, "/home/owner/Projects/warehouse-suite/web", "web")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := EnsureRepo(s, projectID, gcd, "/home/owner/Projects/warehouse-suite/web", "web")
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Fatalf("EnsureRepo not idempotent: first call id=%d, second call id=%d", id1, id2)
	}

	var count int
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM repos WHERE git_common_dir=?`, gcd).Scan(&count)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("repos rows for %q = %d, want exactly 1", gcd, count)
	}
}
