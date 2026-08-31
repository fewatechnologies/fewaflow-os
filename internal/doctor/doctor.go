// Package doctor implements `fw doctor`: the estate-health checks the plan
// (Task 17) and spec (§10 ops/preflight, §13 surviving Claude Code's own
// upgrades) call for.
//
// Two independent jobs live here, on purpose:
//
//   - Preflight reruns the OPS checks a healthy daemon needs before it can
//     even start (disk, port, DB integrity) -- this is what
//     `ExecStartPre=fw doctor --preflight` runs, so it must fail LOUDLY
//     rather than let systemd burn its restart budget into a silent
//     `failed` unit (spec §10).
//   - Audit reconciles the DB's picture of the estate (sessions, tasks,
//     worktrees) against reality -- git and the filesystem -- and reports
//     counts. It is a diagnostic, not an enforcement point: it never fails
//     hard, it just tells the owner what it found.
//
// Selftest (selftest.go) is a third, distinct job: proving the GATES
// themselves still block, not the estate around them. See that file's doc
// comment and spec §13.
//
// doctor only CONSUMES internal/store, internal/gitid, internal/hook and
// internal/gates -- it never reimplements what they already do, and it
// never reaches into internal/daemon (the daemon's own preflight is a
// separate, narrower check run at `fw serve` startup; doctor's is the
// broader, standalone diagnostic wired into `fw doctor`).
package doctor

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/store"

	_ "modernc.org/sqlite" // the read-only PRAGMA quick_check driver; store.Open is not used here so Preflight never creates/migrates a DB as a side effect
)

// Check is one named diagnostic outcome. OK is the pass/fail verdict; Detail
// is always populated (even on a pass) so `fw doctor` has something concrete
// to print, never a bare checkmark.
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// Report is the result of one doctor run: an ordered set of checks. Nothing
// in this package aggregates a Report into a single pass/fail exit code --
// that policy (e.g. "a failed selftest check refuses RED-tier work, GREEN
// continues", spec §13) belongs to the orchestrator that wires the CLI, not
// to doctor itself.
type Report struct {
	Checks []Check
}

// OK reports whether every check in the report passed. A convenience for a
// caller that just wants one bit, e.g. `fw doctor`'s process exit code.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if !c.OK {
			return false
		}
	}
	return true
}

func (r *Report) add(name string, ok bool, detail string) {
	r.Checks = append(r.Checks, Check{Name: name, OK: ok, Detail: detail})
}

// minFreeDiskBytes mirrors the daemon's own floor (spec §10, §11): the disk
// is at 90% full in production, so refuse rather than let an unbounded write
// fill it.
const minFreeDiskBytes = 10 * 1024 * 1024 * 1024 // 10 GB

// healthzTimeout bounds the "is this port already held by OUR OWN healthy
// daemon" probe. Short: a doctor run must never hang waiting on a wedged
// process holding the port.
const healthzTimeout = 500 * time.Millisecond

// Preflight reruns the ops checks from spec §10 that `ExecStartPre=fw doctor
// --preflight` depends on. Every check runs and reports independently --
// unlike the daemon's own internal preflight (which stops at the first
// failure before binding its socket), `fw doctor` is a diagnostic a human
// (or systemd's captured stdout) reads, so a disk-space problem must not
// hide a corrupt DB or a real port conflict behind it.
func Preflight(dbPath, addr string) Report {
	var r Report
	checkDiskFree(&r, dbPath)
	checkPortBindable(&r, addr)
	checkDBIntegrity(&r, dbPath)
	return r
}

// checkDiskFree statfs's the DB path's directory (or the nearest existing
// ancestor, since the directory may not exist yet on a fresh install) and
// reports whether free space clears the 10 GB floor.
func checkDiskFree(r *Report, dbPath string) {
	const name = "disk-free"
	dir := nearestExistingDir(filepath.Dir(dbPath))

	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		r.add(name, false, fmt.Sprintf("statfs %s: %v", dir, err))
		return
	}
	free := stat.Bavail * uint64(stat.Bsize)
	if free <= minFreeDiskBytes {
		r.add(name, false, fmt.Sprintf("%s has %.2f GB free, need > 10 GB", dir, gib(free)))
		return
	}
	r.add(name, true, fmt.Sprintf("%s has %.2f GB free", dir, gib(free)))
}

func gib(b uint64) float64 { return float64(b) / (1 << 30) }

// checkPortBindable proves addr is bindable, OR -- if it's not -- that
// whatever is already holding it is OUR OWN healthy daemon. A 200 from
// GET /healthz on that address is health, not a conflict: `fw doctor
// --preflight` runs from ExecStartPre on every restart, including a routine
// one where the old instance hasn't exited yet, and treating that as a hard
// failure would make the daemon fight itself out of a clean restart.
func checkPortBindable(r *Report, addr string) {
	const name = "port-bindable"
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		ln.Close()
		r.add(name, true, fmt.Sprintf("%s is free", addr))
		return
	}

	if healthy, detail := healthzOK(addr); healthy {
		r.add(name, true, fmt.Sprintf("%s is held by our own healthy daemon (%s)", addr, detail))
		return
	}

	r.add(name, false, fmt.Sprintf("%s is not bindable and not answering a healthy /healthz: %v", addr, err))
}

// healthzOK asks whatever is on addr for /healthz and reports true only on a
// 200. Any other outcome (connection refused, timeout, non-200, a body that
// doesn't even look like ours) is NOT healthy -- this must never be the
// generous branch, since the whole point is distinguishing "this is really
// us" from "something else squatted on our port".
func healthzOK(addr string) (bool, string) {
	client := &http.Client{Timeout: healthzTimeout}
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("healthz returned %s", resp.Status)
	}
	return true, "healthz 200"
}

// checkDBIntegrity opens the DB path READ-ONLY and runs PRAGMA quick_check.
// A missing file is fine -- it's a DB `fw serve` has not created yet, not
// corruption -- matching the daemon's own preflight semantics (spec §10:
// "never panic on a corrupt DB").
func checkDBIntegrity(r *Report, dbPath string) {
	const name = "db-integrity"
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		r.add(name, true, fmt.Sprintf("%s does not exist yet -- nothing to check", dbPath))
		return
	}

	db, err := sql.Open("sqlite", dbPath+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		r.add(name, false, fmt.Sprintf("open %s read-only: %v", dbPath, err))
		return
	}
	defer db.Close()

	var result string
	if err := db.QueryRow(`PRAGMA quick_check`).Scan(&result); err != nil {
		r.add(name, false, fmt.Sprintf("quick_check %s: %v", dbPath, err))
		return
	}
	if result != "ok" {
		r.add(name, false, fmt.Sprintf("quick_check %s: %s", dbPath, result))
		return
	}
	r.add(name, true, fmt.Sprintf("%s passes quick_check", dbPath))
}

// nearestExistingDir walks up from dir until it finds a directory that
// exists on disk -- the DB's parent directory is often not created yet on a
// fresh install, and statfs needs something real to inspect.
func nearestExistingDir(dir string) string {
	for {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

// Audit reconciles the DB's picture of the estate against reality. Every
// check reports a COUNT; none of them fail hard on what they find --
// `fw doctor` is meant to be run often and cheaply, and a nonzero count is
// information for the owner, not a crash.
func Audit(s *store.Store) Report {
	var r Report
	auditDeadSessionLocks(s, &r)
	auditStalledTasks(s, &r)
	auditOrphanWorktreeRows(s, &r)
	auditRogueWorktrees(s, &r)
	return r
}

// auditDeadSessionLocks finds locks still held by a session the DB itself
// already believes is 'dead' -- normally the reaper releases these
// (internal/daemon/reaper.go markDead), so a nonzero count here means the
// reaper missed one, not that doctor enforces anything new.
func auditDeadSessionLocks(s *store.Store, r *Report) {
	const name = "dead-sessions-holding-locks"
	type row struct{ scope, sid string }
	var rows []row

	err := s.Read(func(db *sql.DB) error {
		q, err := db.Query(`
			SELECT locks.scope, locks.sid FROM locks
			JOIN sessions ON sessions.sid = locks.sid
			WHERE sessions.state = 'dead'`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var rr row
			if err := q.Scan(&rr.scope, &rr.sid); err != nil {
				return err
			}
			rows = append(rows, rr)
		}
		return q.Err()
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("query failed: %v", err))
		return
	}
	if len(rows) == 0 {
		r.add(name, true, "0 dead sessions holding locks")
		return
	}
	parts := make([]string, 0, len(rows))
	for _, rr := range rows {
		parts = append(parts, fmt.Sprintf("%s(sid=%s)", rr.scope, rr.sid))
	}
	r.add(name, false, fmt.Sprintf("%d dead session(s) still hold locks: %s", len(rows), strings.Join(parts, ", ")))
}

// auditStalledTasks finds tasks marked 'in_progress' (spec §4: unclaimed ->
// claimed -> in_progress -> in_review -> done) with zero running agents --
// a task that looks like it's being worked but isn't.
func auditStalledTasks(s *store.Store, r *Report) {
	const name = "stalled-in-progress-tasks"
	var ids []int64

	err := s.Read(func(db *sql.DB) error {
		q, err := db.Query(`
			SELECT id FROM tasks
			WHERE status = 'in_progress'
			  AND id NOT IN (SELECT task_id FROM agents WHERE state = 'running')`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var id int64
			if err := q.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return q.Err()
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("query failed: %v", err))
		return
	}
	if len(ids) == 0 {
		r.add(name, true, "0 stalled in_progress tasks")
		return
	}
	r.add(name, false, fmt.Sprintf("%d task(s) are 'in_progress' with 0 running agents: %v", len(ids), ids))
}

// auditOrphanWorktreeRows finds worktrees rows whose path no longer exists
// on disk -- someone (or something) removed the directory out from under
// the DB's projection of it.
func auditOrphanWorktreeRows(s *store.Store, r *Report) {
	const name = "orphan-worktree-rows"
	var paths []string

	err := s.Read(func(db *sql.DB) error {
		q, err := db.Query(`SELECT path FROM worktrees`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var p string
			if err := q.Scan(&p); err != nil {
				return err
			}
			paths = append(paths, p)
		}
		return q.Err()
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("query failed: %v", err))
		return
	}

	var missing []string
	for _, p := range paths {
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			missing = append(missing, p)
		}
		// any other stat error (permission denied, a transient FS hiccup) is
		// inconclusive, not proof of absence -- do not flag it as orphaned.
	}
	if len(missing) == 0 {
		r.add(name, true, fmt.Sprintf("0 orphan worktree rows (checked %d)", len(paths)))
		return
	}
	r.add(name, false, fmt.Sprintf("%d worktree row(s) point to a path that no longer exists on disk: %s", len(missing), strings.Join(missing, ", ")))
}

// auditRogueWorktrees is best-effort (spec's own word for this check): for
// every registered repo, it runs `git worktree list --porcelain` and flags
// anything on disk that isn't a (dev,ino) already known to the worktrees
// table for that repo's project. A repo whose path is gone, or that git
// simply refuses to talk to, is skipped rather than failing the whole
// check -- this is a diagnostic, not a boundary.
//
// Identity is always (dev,ino) via gitid.Identify, never a path string
// (spec §4.1) -- the DB and git can each report the same worktree with a
// differently-spelled path (symlink, trailing slash) and that must not read
// as "rogue".
func auditRogueWorktrees(s *store.Store, r *Report) {
	const name = "rogue-worktrees-on-disk"

	type repoRow struct {
		id, projectID int64
		path          string
	}
	var repos []repoRow
	err := s.Read(func(db *sql.DB) error {
		q, err := db.Query(`SELECT id, project_id, path FROM repos`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var rr repoRow
			if err := q.Scan(&rr.id, &rr.projectID, &rr.path); err != nil {
				return err
			}
			repos = append(repos, rr)
		}
		return q.Err()
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("query failed: %v", err))
		return
	}
	if len(repos) == 0 {
		r.add(name, true, "0 registered repos to check (best-effort)")
		return
	}

	// known[project_id] is the set of (dev,ino) already tracked in the
	// worktrees table for that project. worktrees carries project_id, not
	// repo_id (spec §4.0: a project can hold multiple repos or zero), so a
	// disk worktree is matched against every worktree row for the repo's
	// PROJECT -- the closest linkage the schema actually offers.
	known := map[int64]map[[2]uint64]bool{}
	err = s.Read(func(db *sql.DB) error {
		q, err := db.Query(`SELECT project_id, path FROM worktrees`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var pid int64
			var p string
			if err := q.Scan(&pid, &p); err != nil {
				return err
			}
			dev, ino, _, err := gitid.Identify(p)
			if err != nil {
				continue // already surfaced by auditOrphanWorktreeRows
			}
			if known[pid] == nil {
				known[pid] = map[[2]uint64]bool{}
			}
			known[pid][[2]uint64{dev, ino}] = true
		}
		return q.Err()
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("query failed: %v", err))
		return
	}

	var rogue []string
	skipped := 0
	for _, repo := range repos {
		out, err := exec.Command("git", "-C", repo.path, "worktree", "list", "--porcelain").Output()
		if err != nil {
			skipped++ // repo path gone, not a repo any more, permission denied -- best-effort
			continue
		}
		mainDev, mainIno, _, mainErr := gitid.Identify(repo.path)
		for _, wtPath := range parseWorktreePorcelain(string(out)) {
			dev, ino, _, err := gitid.Identify(wtPath)
			if err != nil {
				continue
			}
			if mainErr == nil && dev == mainDev && ino == mainIno {
				continue // the main checkout itself, not a task worktree
			}
			if known[repo.projectID][[2]uint64{dev, ino}] {
				continue
			}
			rogue = append(rogue, wtPath)
		}
	}

	checked := len(repos) - skipped
	switch {
	case len(rogue) > 0:
		r.add(name, false, fmt.Sprintf("%d worktree(s) on disk are not in the worktrees table: %s", len(rogue), strings.Join(rogue, ", ")))
	case skipped > 0:
		r.add(name, true, fmt.Sprintf("0 rogue worktrees across %d repo(s) (%d skipped, best-effort)", checked, skipped))
	default:
		r.add(name, true, fmt.Sprintf("0 rogue worktrees across %d repo(s)", checked))
	}
}

// parseWorktreePorcelain extracts every "worktree <path>" line from `git
// worktree list --porcelain` output -- the one line per entry this check
// needs; the remaining porcelain fields (HEAD, branch, detached, locked) are
// not needed here.
func parseWorktreePorcelain(out string) []string {
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, strings.TrimSpace(p))
		}
	}
	return paths
}
