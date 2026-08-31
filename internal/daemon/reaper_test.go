package daemon

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// bogusBootID never matches the real machine's boot_id (proc.Alive reads it
// fresh from /proc/sys/kernel/random/boot_id on every call), so proc.Alive
// deterministically returns (false, nil) for it -- the same mechanism
// internal/proc's own TestDifferentBootIDIsNotAlive relies on. This drives
// the reaper's suspect/dead state machine without depending on any real
// process's lifetime.
const bogusBootID = "00000000-0000-0000-0000-000000000000"

// bogusPGID exceeds any real pid_max, so hasProcessInGroup reliably finds no
// matching process and a suspect session is free to be promoted to dead.
const bogusPGID = 1999999999

func newReaperTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "reaper.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func seedProjectAndSession(t *testing.T, s *store.Store, sid, bootID string, pgid int) {
	t.Helper()
	err := s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'t','/p',1,1,'t')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO sessions(sid,boot_id,pid,pid_starttime,pgid,host,project_id,state,suspect_ticks)
			VALUES(?,?,1,1,?,?,1,'live',0)`, sid, bootID, pgid, "h")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func sessionState(t *testing.T, s *store.Store, sid string) (state string, ticks int) {
	t.Helper()
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT state, suspect_ticks FROM sessions WHERE sid=?`, sid).Scan(&state, &ticks)
	})
	if err != nil {
		t.Fatal(err)
	}
	return state, ticks
}

// /proc gone => SUSPECT, never DEAD on the first tick. A live session
// blocked on a long subagent must never be reaped -- that is two managers in
// one worktree, the exact failure this design exists to avoid.
func TestReaperMarksSuspectNotDeadOnFirstMiss(t *testing.T) {
	s := newReaperTestStore(t)
	seedProjectAndSession(t, s, "sid1", bogusBootID, bogusPGID)

	dead, err := Reap(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(dead) != 0 {
		t.Fatalf("a first miss must never reap: got dead=%v", dead)
	}
	state, ticks := sessionState(t, s, "sid1")
	if state != "suspect" {
		t.Fatalf("state = %q, want suspect", state)
	}
	if ticks != 1 {
		t.Fatalf("suspect_ticks = %d, want 1", ticks)
	}
}

// After suspectTicksToDeath consecutive misses (and no corroborating
// process left in the session's process group), the session promotes to
// dead -- and its locks are released and its owned tasks orphaned with
// claim_seq bumped.
func TestReaperPromotesToDeadAfterNTicks(t *testing.T) {
	s := newReaperTestStore(t)
	seedProjectAndSession(t, s, "sid1", bogusBootID, bogusPGID)

	err := s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO tasks(id,project_id,title,status,owner_sid,claim_seq) VALUES(1,1,'x','claimed','sid1',5)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO locks(scope,sid,task_id,token,expires_at) VALUES('deploy:x','sid1',1,1,9999999999)`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	var dead []string
	for i := 0; i < suspectTicksToDeath; i++ {
		dead, err = Reap(s)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(dead) != 1 || dead[0] != "sid1" {
		t.Fatalf("after %d ticks: dead = %v, want [sid1]", suspectTicksToDeath, dead)
	}

	state, _ := sessionState(t, s, "sid1")
	if state != "dead" {
		t.Fatalf("state = %q, want dead", state)
	}

	var taskStatus string
	var claimSeq int
	if err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status, claim_seq FROM tasks WHERE id=1`).Scan(&taskStatus, &claimSeq)
	}); err != nil {
		t.Fatal(err)
	}
	if taskStatus != "orphaned" {
		t.Fatalf("task status = %q, want orphaned", taskStatus)
	}
	if claimSeq != 6 {
		t.Fatalf("claim_seq = %d, want bumped to 6", claimSeq)
	}

	var lockCount int
	if err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM locks WHERE sid='sid1'`).Scan(&lockCount)
	}); err != nil {
		t.Fatal(err)
	}
	if lockCount != 0 {
		t.Fatalf("locks held by the dead session = %d, want 0 (released)", lockCount)
	}
}

// If /proc is unreadable, we do NOT know whether the session is alive.
// Reaping everything we cannot see would adopt every in-flight task on the
// machine at once. The real trigger (hidepid, a container boundary, a
// permissions change) cannot be fabricated from a Go test without root or
// namespace tricks, so this injects a failing procAliveFunc -- an override
// point that exists ONLY in this package's _test.go files; production always
// calls the real proc.Alive.
func TestReaperDoesNothingWhenProcUnreadable(t *testing.T) {
	s := newReaperTestStore(t)
	seedProjectAndSession(t, s, "sid1", bogusBootID, bogusPGID)

	old := procAliveFunc
	procAliveFunc = func(bootID string, pid int, starttime uint64) (bool, error) {
		return false, errors.New("simulated: /proc unreadable")
	}
	defer func() { procAliveFunc = old }()

	dead, err := Reap(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(dead) != 0 {
		t.Fatalf("an unreadable /proc must never be treated as dead: got %v", dead)
	}
	state, ticks := sessionState(t, s, "sid1")
	if state != "live" || ticks != 0 {
		t.Fatalf("an unreadable /proc must change NOTHING: state=%q ticks=%d, want live/0", state, ticks)
	}
}

// A genuinely live session (proc.Alive true) must reset suspect_ticks to 0
// and stay/return to 'live', even after prior misses.
func TestReaperKeepsLiveSessionLive(t *testing.T) {
	s := newReaperTestStore(t)
	// Use THIS test process's own real identity: it is definitely alive.
	// (Mirrors internal/proc's own TestSelfIsAlive strategy.)
	old := procAliveFunc
	procAliveFunc = func(bootID string, pid int, starttime uint64) (bool, error) {
		return true, nil
	}
	defer func() { procAliveFunc = old }()

	seedProjectAndSession(t, s, "sid1", bogusBootID, bogusPGID)
	// Pre-seed a suspect tick to prove a live tick resets it.
	if err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE sessions SET state='suspect', suspect_ticks=2 WHERE sid='sid1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dead, err := Reap(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(dead) != 0 {
		t.Fatalf("a live session must never be reaped: got %v", dead)
	}
	state, ticks := sessionState(t, s, "sid1")
	if state != "live" || ticks != 0 {
		t.Fatalf("state=%q ticks=%d, want live/0", state, ticks)
	}
}

func TestReaperKeepsRecentUnprobeableCodexSessionLive(t *testing.T) {
	s := newReaperTestStore(t)
	seedProjectAndSession(t, s, "codex-heartbeat", bogusBootID, bogusPGID)
	if err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE sessions SET provider='codex', pid=0, pid_starttime=0, seen_at=unixepoch() WHERE sid='codex-heartbeat'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dead, err := Reap(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(dead) != 0 {
		t.Fatalf("recent Codex heartbeat was reaped: %v", dead)
	}
	state, ticks := sessionState(t, s, "codex-heartbeat")
	if state != "live" || ticks != 0 {
		t.Fatalf("state=%q ticks=%d, want live/0", state, ticks)
	}
}
