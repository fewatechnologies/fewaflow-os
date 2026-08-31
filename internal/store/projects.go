package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
)

// Project mirrors a row of the projects table. A project is a CONTAINER,
// not a repo -- it may hold 0..N repos (commerce-platform, warehouse-suite), or none at
// all (notes-lab is a first-class project with zero git repos). See
// docs/superpowers/specs/2026-07-14-fewaflow-os-design.md §4.0.
type Project struct {
	ID          int64
	Tag         string
	RootPath    string
	RootDev     uint64
	RootIno     uint64
	Name        string
	Provisional bool
}

// EnsureProject upserts a project by its (root_dev, root_ino) identity --
// the ONLY stable identity for a project per spec §4.0: text paths can be
// symlinked, bind-mounted, or case-folded differently across calls, but the
// kernel's (dev,ino) cannot. If a project already exists at that identity
// its id is returned unchanged (no update -- an existing project's tag/name
// is owner-editable and must not be clobbered by a later onboarding pass).
// Otherwise a new PROVISIONAL project is inserted.
//
// This must be idempotent: SessionStart re-fires on every `/clear` (spec
// §12.1 blocker #5), so calling EnsureProject twice for the same (dev,ino)
// has to return the same id, never insert a duplicate row.
//
// If tag is empty it is derived from rootPath's basename; if name is empty
// it defaults to the (possibly derived) tag. Since tag is UNIQUE, a
// collision against an existing project's tag is resolved by appending
// -2, -3, ... until a free tag is found.
func EnsureProject(s *Store, rootPath string, dev, ino uint64, tag, name string) (int64, error) {
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT id FROM projects WHERE root_dev=? AND root_ino=?`, dev, ino).Scan(&id)
		if err == nil {
			return nil // already registered -- idempotent no-op.
		}
		if err != sql.ErrNoRows {
			return err
		}

		baseTag := tag
		if baseTag == "" {
			baseTag = filepath.Base(rootPath)
		}
		uniqueTag, err := uniqueProjectTag(tx, baseTag)
		if err != nil {
			return err
		}

		projName := name
		if projName == "" {
			projName = uniqueTag
		}

		res, err := tx.Exec(
			`INSERT INTO projects(tag, root_path, root_dev, root_ino, name, provisional) VALUES(?,?,?,?,?,1)`,
			uniqueTag, rootPath, dev, ino, projName,
		)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// uniqueProjectTag finds a tag that doesn't collide with an existing
// projects.tag, appending -2, -3, ... to base as needed. Must run inside
// the same transaction as the INSERT it guards, otherwise two concurrent
// EnsureProject calls could race between the SELECT and the INSERT.
func uniqueProjectTag(tx *sql.Tx, base string) (string, error) {
	if base == "" {
		base = "project"
	}
	candidate := base
	for n := 2; ; n++ {
		var exists int
		err := tx.QueryRow(`SELECT 1 FROM projects WHERE tag=?`, candidate).Scan(&exists)
		if err == sql.ErrNoRows {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
}

// EnsureRepo upserts a repo by its git_common_dir identity -- the ground
// truth for repo identity per spec §4.0 (CommonDir resolves correctly even
// from inside a linked worktree). Idempotent for the same reason as
// EnsureProject: a repeated call for the same git_common_dir returns the
// existing row's id rather than inserting a duplicate or changing its
// project_id -- a repo's project assignment, once made, is not silently
// reassigned by a later session that happens to reach it from a different
// project's directory tree (spec §6.1's worktree-nested-in-another-project
// case).
func EnsureRepo(s *Store, projectID int64, gcd, path, name string) (int64, error) {
	var id int64
	err := s.Write(func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT id FROM repos WHERE git_common_dir=?`, gcd).Scan(&id)
		if err == nil {
			return nil // already registered -- idempotent no-op.
		}
		if err != sql.ErrNoRows {
			return err
		}

		res, err := tx.Exec(
			`INSERT INTO repos(project_id, git_common_dir, path, name) VALUES(?,?,?,?)`,
			projectID, gcd, path, name,
		)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// ProjectByID returns the project identity needed by onboarding decisions.
func ProjectByID(s *Store, id int64) (Project, error) {
	var p Project
	err := s.Read(func(db *sql.DB) error {
		var provisional int
		if err := db.QueryRow(`SELECT id,tag,root_path,root_dev,root_ino,name,provisional FROM projects WHERE id=?`, id).
			Scan(&p.ID, &p.Tag, &p.RootPath, &p.RootDev, &p.RootIno, &p.Name, &provisional); err != nil {
			return err
		}
		p.Provisional = provisional == 1
		return nil
	})
	return p, err
}

// MoveRepoProjectIfCurrent repairs the old broad-home onboarding case while
// preserving the no-silent-reassignment rule for every other repo. The
// caller must provide the exact old project id it already resolved.
func MoveRepoProjectIfCurrent(s *Store, repoID, fromProjectID, toProjectID int64) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE repos SET project_id=? WHERE id=? AND project_id=?`, toProjectID, repoID, fromProjectID)
		return err
	})
}

// ResolveProjectByCwd finds the registered project whose root_path is cwd
// itself or a path-component ancestor of it, and returns its id. When
// several registered roots are ancestors (which shouldn't normally happen,
// since project roots shouldn't nest, but is not assumed away here), the
// LONGEST matching root_path wins -- the most specific registration.
//
// Returns (0, false, nil) if no registered project's root_path bounds cwd,
// which is the signal to the caller (OnboardFromCwd) that a new provisional
// project must be created.
func ResolveProjectByCwd(s *Store, cwd string) (int64, bool, error) {
	var (
		id      int64
		found   bool
		bestLen = -1
	)
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT id, root_path FROM projects`)
		if err != nil {
			return err
		}
		defer rows.Close()

		for rows.Next() {
			var pid int64
			var root string
			if err := rows.Scan(&pid, &root); err != nil {
				return err
			}
			if !isAncestorOrSelf(root, cwd) {
				continue
			}
			if len(root) > bestLen {
				bestLen = len(root)
				id = pid
				found = true
			}
		}
		return rows.Err()
	})
	return id, found, err
}

// isAncestorOrSelf reports whether root is cwd itself or a path-component
// ancestor of cwd. A plain string prefix is not enough -- "/p" must not
// match "/pea" -- so a path separator (or exact equality) is required at
// the boundary.
func isAncestorOrSelf(root, cwd string) bool {
	if root == cwd {
		return true
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(cwd, strings.TrimSuffix(root, sep)+sep)
}
