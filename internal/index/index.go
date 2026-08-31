// Package index owns the repo map -- the precomputed
// (file_path, blob_sha, symbols_json) table injected into a session instead
// of letting it re-explore the tree from scratch (spec §11.2, "no
// re-exploration": inject a cached repo map; §12.3 kill re-exploration).
//
// The one rule that shapes the whole package (spec §6.2): `fw index` NEVER
// runs at session start -- not lazily, not "if stale". Measured: a
// 3,378-file / 32.6MB repo is a 3-15 second tree-sitter-class job, and
// /fw-start's entire deterministic budget is ~35ms. A stale map served
// instantly, marked stale, beats a fresh one served in 15 seconds.
//
// So this package is split in two, deliberately asymmetric, halves:
//
//   - GetMap is the ONLY function allowed on the /fw-start path: a single
//     indexed SELECT against repo_map. No git, no parsing, no filesystem
//     walk. It is safe to call synchronously from a hook.
//   - Refresh is the expensive, INCREMENTAL background job -- driven by
//     gitid.TrackedBlobs (~10ms; never `git status`, measured 618ms on a
//     large repo) diffed against the blob_sha already on file, so a typical
//     commit that changes ~5 files costs ~5 re-parses, not 3,378. It is
//     called only by the daemon's continuous low-priority pre-warm loop
//     (plan Task 15), never by a gate or by GetMap.
package index

import (
	"database/sql"
	"path/filepath"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// File is one file's entry in a repo's map.
type File struct {
	Path        string
	BlobSHA     string
	SymbolsJSON string
}

// Map is a repo's whole precomputed map as served to a session.
type Map struct {
	RepoID int64
	Files  []File
	// Stale is true when this repo has never been indexed at all (zero
	// rows in repo_map for it). It does NOT mean "behind HEAD" -- GetMap
	// never touches git and so cannot know that; only a background
	// Refresh can, and the caller should schedule one whenever Stale is
	// true. A repo WITH rows is served as-is even if a little behind HEAD:
	// a stale map served instantly beats a fresh one served in 15 seconds
	// (spec §6.2).
	Stale bool
}

// GetMap is the ONLY function in this package safe to call from the
// /fw-start deterministic path. It is a single SELECT keyed on the
// (repo_id, file_path) primary key -- no git invocation, no parsing --
// so it is fast regardless of whether the repo has ever been indexed.
func GetMap(s *store.Store, repoID int64) (Map, error) {
	m := Map{RepoID: repoID}
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(
			`SELECT file_path, blob_sha, symbols_json FROM repo_map WHERE repo_id=? ORDER BY file_path`, repoID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f File
			var symbols sql.NullString
			if err := rows.Scan(&f.Path, &f.BlobSHA, &symbols); err != nil {
				return err
			}
			f.SymbolsJSON = symbols.String
			m.Files = append(m.Files, f)
		}
		return rows.Err()
	})
	m.Stale = len(m.Files) == 0
	return m, err
}

// blobShas returns the blob_sha currently on file for every path indexed
// under repoID, for Refresh's diff against gitid.TrackedBlobs.
func blobShas(s *store.Store, repoID int64) (map[string]string, error) {
	out := map[string]string{}
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT file_path, blob_sha FROM repo_map WHERE repo_id=?`, repoID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p, sha string
			if err := rows.Scan(&p, &sha); err != nil {
				return err
			}
			out[p] = sha
		}
		return rows.Err()
	})
	return out, err
}

func upsertFile(s *store.Store, repoID int64, path, blobSHA, symbolsJSON string) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO repo_map(repo_id, file_path, blob_sha, symbols_json) VALUES(?,?,?,?)
			 ON CONFLICT(repo_id, file_path) DO UPDATE SET blob_sha=excluded.blob_sha, symbols_json=excluded.symbols_json`,
			repoID, path, blobSHA, symbolsJSON,
		)
		return err
	})
}

func deleteFile(s *store.Store, repoID int64, path string) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM repo_map WHERE repo_id=? AND file_path=?`, repoID, path)
		return err
	})
}

// absPath is a small helper used by Refresh to read a tracked file's
// content off disk given repoDir + its tracked-relative path.
func absPath(repoDir, relPath string) string {
	return filepath.Join(repoDir, relPath)
}
