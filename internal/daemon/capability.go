package daemon

import (
	"database/sql"
	"errors"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// WriteCapability publishes (or refreshes) sid's capability file. c.SID is
// forced to sid so a caller cannot accidentally write under the wrong name.
func WriteCapability(sid string, c capfile.Capability) error {
	c.SID = sid
	return capfile.Write(c)
}

// CapabilityRefresher is the goroutine that keeps every LIVE session's
// capability file from expiring. Gates read the capability file, never
// SQLite (spec §5.2) -- so this refresher is what makes a daemon blip under
// the TTL invisible, and a truly dead daemon let leases EXPIRE so gates fail
// closed automatically with no death-detection code anywhere.
//
// Reading which sessions are live is fine from any goroutine -- store.Read
// uses the read-only connection pool. Only WRITES to SQLite are restricted
// to the Writer goroutine; this refresher writes only capability files.
type CapabilityRefresher struct {
	store    *store.Store
	interval time.Duration
	stop     chan struct{}
	done     chan struct{}
}

// NewCapabilityRefresher builds a refresher. Call Start to begin ticking.
func NewCapabilityRefresher(s *store.Store) *CapabilityRefresher {
	return &CapabilityRefresher{
		store:    s,
		interval: capfile.RefreshInterval,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// Start begins the refresh ticker in its own goroutine.
func (c *CapabilityRefresher) Start() { go c.run() }

// Stop halts the ticker and waits for the goroutine to exit. Safe to call
// once, after Start.
func (c *CapabilityRefresher) Stop() {
	close(c.stop)
	<-c.done
}

func (c *CapabilityRefresher) run() {
	defer close(c.done)
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			c.refreshAll()
		case <-c.stop:
			return
		}
	}
}

type liveSessionRow struct {
	sid       string
	projectID int64
	repoID    *int64
}

// refreshAll re-writes the capability file for every session the store
// currently says is 'live', bumping ExpiresAt to now+TTL. It PRESERVES
// whatever task/branch/worktree/claim_seq/deploy_locks the capability
// already carries -- those are set by whoever bound the session to a task;
// this goroutine's only job is to keep the lease from expiring. A session
// with no capability file yet gets a bare one seeded from what the store
// knows (project_id, repo_id), which the next claim will fill in.
func (c *CapabilityRefresher) refreshAll() {
	sessions, err := c.liveSessions()
	if err != nil {
		// Best-effort: a transient read failure just means this tick does
		// nothing. The reaper and /healthz surface persistent DB trouble.
		return
	}
	for _, s := range sessions {
		cap, err := capfile.Read(s.sid)
		if err != nil && !errors.Is(err, capfile.ErrExpired) {
			// Missing, corrupt, or otherwise unreadable -- seed fresh rather
			// than propagate an error for a file we're about to overwrite.
			cap = capfile.Capability{ProjectID: s.projectID, RepoID: s.repoID}
		}
		cap.SID = s.sid
		cap.ProjectID = s.projectID
		cap.RepoID = s.repoID
		cap.ExpiresAt = time.Now().Add(capfile.TTL)
		_ = capfile.Write(cap)
	}
}

func (c *CapabilityRefresher) liveSessions() ([]liveSessionRow, error) {
	var out []liveSessionRow
	err := c.store.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT sid, project_id, repo_id FROM sessions WHERE state='live'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s liveSessionRow
			var repoID sql.NullInt64
			if err := rows.Scan(&s.sid, &s.projectID, &repoID); err != nil {
				return err
			}
			if repoID.Valid {
				v := repoID.Int64
				s.repoID = &v
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}
