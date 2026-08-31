package daemon

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/proc"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// suspectTicksToDeath is how many consecutive missed liveness ticks a
// session must accumulate before it may even be CONSIDERED for promotion to
// 'dead'. A live session blocked on a long subagent must never be reaped on
// a single miss -- that would let a second manager start in the same
// worktree, which is the exact failure this whole design exists to avoid.
const suspectTicksToDeath = 3

// Codex IDE hooks do not always expose a parent process that can be safely
// probed from /proc. A PostToolUse heartbeat is authoritative while it is
// recent; SessionEnd releases ownership promptly once Codex closes. This
// grace period only applies to unprobeable Codex sessions, never to normal
// Claude or process-backed sessions.
const codexHeartbeatGrace = 10 * time.Minute

// procAliveFunc is proc.Alive, indirected so tests can inject a failure that
// simulates an unreadable /proc (hidepid, a container boundary, a
// permissions change) -- state Go's testing package cannot fabricate against
// the real kernel. Production always uses the real proc.Alive.
var procAliveFunc = proc.Alive

type reapSession struct {
	sid       string
	provider  string
	bootID    string
	pid       int
	starttime uint64
	pgid      int
	seenAt    int64
}

// Reap runs one liveness tick over every session in state 'live' or
// 'suspect' and returns the sids promoted to 'dead' THIS tick.
//
// Tri-state liveness (spec §4.2, §5.4):
//   - proc.Alive == (true, nil)  -> state='live', suspect_ticks=0
//   - proc.Alive == (false, nil) -> state='suspect', suspect_ticks++
//   - proc.Alive returns an error (unreadable /proc) -> UNKNOWN. Change
//     NOTHING for that session and skip it entirely. Reaping everything you
//     cannot see would adopt every in-flight task on the machine at once --
//     the worst possible failure mode.
//
// A 'suspect' session is promoted to 'dead' only once suspect_ticks reaches
// suspectTicksToDeath AND a corroborating signal confirms no process remains
// in its process group (hasProcessInGroup). Requiring both guards against a
// false-dead call from a single bad /proc read.
//
// On promotion to 'dead': the session's locks are released and its owned
// tasks are marked 'orphaned' with claim_seq bumped, so a stale fencing
// token from the dead session can never again pass the tasks_no_steal
// trigger or an equivalent lock check.
func Reap(s *store.Store) (dead []string, err error) {
	sessions, err := loadLiveSuspect(s)
	if err != nil {
		return nil, err
	}

	for _, sess := range sessions {
		if sess.provider == "codex" && sess.pid == 0 {
			if time.Since(time.Unix(sess.seenAt, 0)) < codexHeartbeatGrace {
				continue
			}
			if err := markDead(s, sess.sid); err != nil {
				return dead, err
			}
			dead = append(dead, sess.sid)
			continue
		}
		alive, aerr := procAliveFunc(sess.bootID, sess.pid, sess.starttime)
		if aerr != nil {
			continue // unknown, not dead -- change nothing, skip
		}

		if alive {
			if err := setLive(s, sess.sid); err != nil {
				return dead, err
			}
			continue
		}

		ticks, err := bumpSuspect(s, sess.sid)
		if err != nil {
			return dead, err
		}
		if ticks < suspectTicksToDeath {
			continue
		}
		if hasProcessInGroup(sess.pgid) {
			// Corroborating signal disagrees: something is still running in
			// this session's process group. Stay 'suspect'; do not promote.
			continue
		}
		if err := markDead(s, sess.sid); err != nil {
			return dead, err
		}
		dead = append(dead, sess.sid)
	}

	// Purge sessions dead for over an hour so the table does not grow without
	// bound over months. Their events/ledger rows are the durable record; the
	// sessions row is disposable once the process is long gone.
	_ = s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM sessions WHERE state='dead' AND seen_at < unixepoch()-3600`)
		return err
	})

	return dead, nil
}

func loadLiveSuspect(s *store.Store) ([]reapSession, error) {
	var out []reapSession
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT sid, COALESCE(provider,'unknown'), boot_id, pid, pid_starttime, pgid, seen_at FROM sessions WHERE state IN ('live','suspect')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r reapSession
			if err := rows.Scan(&r.sid, &r.provider, &r.bootID, &r.pid, &r.starttime, &r.pgid, &r.seenAt); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func setLive(s *store.Store, sid string) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE sessions SET state='live', suspect_ticks=0, seen_at=unixepoch() WHERE sid=?`, sid)
		return err
	})
}

// bumpSuspect marks the session 'suspect' and increments suspect_ticks,
// returning the new tick count.
func bumpSuspect(s *store.Store, sid string) (int, error) {
	var ticks int
	err := s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE sessions SET state='suspect', suspect_ticks=suspect_ticks+1 WHERE sid=?`, sid); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT suspect_ticks FROM sessions WHERE sid=?`, sid).Scan(&ticks)
	})
	return ticks, err
}

// markDead flips the session to 'dead', releases every lock it held, and
// marks every task it owned 'orphaned' -- releasing ownership (owner_sid ->
// NULL) rather than handing it to anyone, and bumping claim_seq so a stale
// fencing token from this session can never again be honoured. Setting
// owner_sid to NULL does not trip the tasks_no_steal trigger, which only
// fires on an owner -> DIFFERENT-owner handoff -- release-then-claim is the
// only path back to 'claimed'.
func markDead(s *store.Store, sid string) error {
	return s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE sessions SET state='dead' WHERE sid=?`, sid); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM locks WHERE sid=?`, sid); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE tasks SET status='orphaned', owner_sid=NULL, claim_seq=claim_seq+1 WHERE owner_sid=?`, sid)
		return err
	})
}

// hasProcessInGroup reports whether any process on the machine currently
// belongs to the given process group id. It is the corroborating signal
// required before a suspect session may be promoted to dead: proc.Alive
// alone can be wrong at the edges (pid reuse racing the exact tick, a
// container boundary), but if the ENTIRE process group is gone then the
// session's shell and everything it spawned are gone too.
//
// Kept deliberately simple, as instructed: a linear scan of /proc/[pid]/stat
// is correct on any host that exposes /proc at all, and cheap at the
// reaper's 30s cadence. If /proc itself cannot be listed, we conservatively
// report true (assume the group might still exist) rather than promote a
// session to dead on missing information -- symmetric with proc.Alive's own
// "unreadable means unknown, never dead" rule.
func hasProcessInGroup(pgid int) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return true
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue // not a pid directory
		}
		g, err := readPgid(pid)
		if err != nil {
			continue // exited between readdir and read, or unreadable -- skip it
		}
		if g == pgid {
			return true
		}
	}
	return false
}

// readPgid reads field 5 (pgrp) of /proc/<pid>/stat, using the same
// last-')'-then-Fields technique as proc.Starttime -- comm (field 2) may
// itself contain spaces and parens.
func readPgid(pid int) (int, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	f := strings.Fields(s[i+2:]) // f[0]=state(3) f[1]=ppid(4) f[2]=pgrp(5)
	if len(f) < 3 {
		return 0, fmt.Errorf("short /proc/%d/stat", pid)
	}
	return strconv.Atoi(f[2])
}
