// Package capfile is the contract between the daemon (which WRITES a per-session
// capability file) and the hook (which READS it to decide a gate).
//
// Why a file and not an RPC: a gate must be fast and must not depend on the
// daemon being reachable at decision time. Reading one small file is ~50µs, no
// socket, no DB, no lock. And the failure semantics fall out for free — the file
// carries an ExpiresAt, so a daemon that dies simply lets every lease expire, and
// gates that need state then fail closed automatically with no liveness code.
package capfile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// ErrExpired means the lease is past ExpiresAt — the daemon has not refreshed it
// within the TTL, so it can no longer be trusted.
var ErrExpired = errors.New("capability lease expired")

// Capability is what a session is currently allowed to act on. The daemon
// refreshes it every RefreshInterval; it is valid for TTL.
type Capability struct {
	SID         string    `json:"sid"`
	ProjectID   int64     `json:"project_id"`
	RepoID      *int64    `json:"repo_id"`   // nil for a repo-less project (e.g. notes-lab)
	TaskID      *int64    `json:"task_id"`   // nil when the session holds no task
	Branch      string    `json:"branch"`    // "" when the task has no repo
	Worktree    string    `json:"worktree"`  // "" when not working in a worktree
	ClaimSeq    int64     `json:"claim_seq"` // fencing token
	DeployLocks []string  `json:"deploy_locks"`
	ExpiresAt   time.Time `json:"expires_at"`
}

const (
	// TTL is how long a written capability stays valid.
	TTL = 60 * time.Second
	// RefreshInterval is how often the daemon should re-write it. Must be < TTL
	// with generous margin so a single missed tick does not expire a live session.
	RefreshInterval = 15 * time.Second
)

// Root is ~/.fewaflow. Overridable for tests via SetRoot.
func Root() string {
	if r := rootOverride; r != "" {
		return r
	}
	return filepath.Join(os.Getenv("HOME"), ".fewaflow")
}

var rootOverride string

// SetRoot overrides Root, for tests.
func SetRoot(p string) { rootOverride = p }

// LiveDir is where per-session capability files live.
func LiveDir() string { return filepath.Join(Root(), "live") }

// Path is the capability file for a session id.
func Path(sid string) string { return filepath.Join(LiveDir(), sid+".json") }

// Write atomically publishes a capability. It writes to a temp file in the same
// directory and renames over the target — rename is atomic on ext4, so a reader
// never sees a half-written file.
func Write(c Capability) error {
	if err := os.MkdirAll(LiveDir(), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(LiveDir(), c.SID+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, Path(c.SID))
}

// Read returns the session's capability. It returns ErrExpired if the lease has
// lapsed (the caller must treat that as "no capability", i.e. fail closed where
// state is required). A missing file returns os.ErrNotExist.
func Read(sid string) (Capability, error) {
	var c Capability
	b, err := os.ReadFile(Path(sid))
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if now().After(c.ExpiresAt) {
		return c, ErrExpired
	}
	return c, nil
}

// Remove deletes a session's capability file (on clean session end).
func Remove(sid string) error {
	err := os.Remove(Path(sid))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// now is indirected so tests can control expiry.
var now = time.Now
