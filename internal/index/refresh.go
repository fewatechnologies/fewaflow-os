package index

import (
	"os"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// maxParseBytes bounds how much of a file Refresh will read and scan for
// symbols. Economy (spec §11): a generated/vendored multi-MB file gains
// nothing from being parsed, and reading it whole would be pure waste on
// every incremental pass that happens to touch it.
const maxParseBytes = 512 * 1024

// RefreshStats summarizes one incremental Refresh pass.
type RefreshStats struct {
	Tracked int // files git currently tracks for this repo
	Parsed  int // files (re-)parsed this pass -- new or changed blob SHA
	Removed int // repo_map rows deleted because the file is no longer tracked
}

// Refresh incrementally re-indexes repoDir into repo_map for repoID. This is
// the expensive half of the package (see package doc) and must be called
// ONLY from the daemon's low-priority continuous pre-warm loop -- never
// from a gate, never from GetMap, never from /fw-start.
//
// The incremental property is the whole point: gitid.TrackedBlobs(repoDir)
// (~10ms via `git ls-files -s`; NEVER `git status`, measured 618ms on a
// large repo) gives path -> blob SHA for every tracked file. Refresh diffs
// that against the blob_sha already stored for repoID and only re-parses a
// path whose SHA is new or has changed. A typical commit changes ~5 files,
// so a typical Refresh does ~5 re-parses, not the whole tree -- the 3-15
// second cold-index cost is paid once, not on every call.
func Refresh(s *store.Store, repoID int64, repoDir string) (RefreshStats, error) {
	var stats RefreshStats

	tracked, err := gitid.TrackedBlobs(repoDir)
	if err != nil {
		return stats, err
	}
	stats.Tracked = len(tracked)

	have, err := blobShas(s, repoID)
	if err != nil {
		return stats, err
	}

	for path, sha := range tracked {
		if have[path] == sha {
			continue // unchanged blob -- the whole point of the diff; skip re-parsing
		}
		symbols := parseSymbols(path, absPath(repoDir, path))
		if err := upsertFile(s, repoID, path, sha, symbols); err != nil {
			return stats, err
		}
		stats.Parsed++
	}

	for path := range have {
		if _, stillTracked := tracked[path]; stillTracked {
			continue
		}
		if err := deleteFile(s, repoID, path); err != nil {
			return stats, err
		}
		stats.Removed++
	}

	return stats, nil
}

// parseSymbols reads path (bounded by maxParseBytes) and returns its
// best-effort symbols JSON. Any read error (permission, a symlink to
// nowhere, a file deleted between TrackedBlobs and here) yields an empty
// symbol set rather than failing the whole Refresh pass -- one unreadable
// file must never block indexing the other 3,377.
func parseSymbols(relPath, diskPath string) string {
	f, err := os.Open(diskPath)
	if err != nil {
		return "[]"
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		return "[]"
	}
	n := fi.Size()
	if n > maxParseBytes {
		n = maxParseBytes
	}
	buf := make([]byte, n)
	if _, err := f.Read(buf); err != nil && n > 0 {
		return "[]"
	}
	return symbolsFor(relPath, buf)
}
