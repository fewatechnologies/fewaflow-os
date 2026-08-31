package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	w *sql.DB // exactly ONE connection. The daemon is the single writer.
	r *sql.DB // read-only pool
}

func Open(path string) (*Store, error) {
	// _txlock=immediate is load-bearing. A DEFERRED txn that reads then writes
	// returns SQLITE_BUSY_SNAPSHOT, which does NOT invoke the busy handler --
	// so busy_timeout cannot save it and retrying the statement never succeeds.
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)" +
		"&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)" +
		"&_pragma=wal_autocheckpoint(0)&_txlock=immediate"
	w, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1) // otherwise database/sql makes the process contend with itself

	r, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&mode=ro")
	if err != nil {
		return nil, err
	}
	r.SetMaxOpenConns(4)

	s := &Store{w: w, r: r}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { s.r.Close(); return s.w.Close() }

func (s *Store) UserVersion() (int, error) {
	var v int
	err := s.w.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}

// migrate is called ONLY by the daemon, and only before it binds its socket.
// Hooks never run DDL.
func (s *Store) migrate() error {
	cur, err := s.UserVersion()
	if err != nil {
		return err
	}
	for v := cur + 1; v <= SchemaVersion; v++ {
		sqlText, ok := migrations[v]
		if !ok {
			return fmt.Errorf("missing migration %d", v)
		}
		tx, err := s.w.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(sqlText); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", v, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, v)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Write runs fn in a BEGIN IMMEDIATE transaction, retrying the WHOLE transaction
// (never just the statement) on BUSY.
func (s *Store) Write(fn func(*sql.Tx) error) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		tx, err := s.w.Begin()
		if err != nil {
			lastErr = err
			time.Sleep(backoff(attempt))
			continue
		}
		if err := fn(tx); err != nil {
			tx.Rollback()
			if isBusy(err) {
				lastErr = err
				time.Sleep(backoff(attempt))
				continue
			}
			return err
		}
		if err := tx.Commit(); err != nil {
			if isBusy(err) {
				lastErr = err
				time.Sleep(backoff(attempt))
				continue
			}
			return err
		}
		return nil
	}
	return fmt.Errorf("write failed after retries: %w", lastErr)
}

func (s *Store) Read(fn func(*sql.DB) error) error { return fn(s.r) }

func isBusy(err error) bool {
	if err == nil {
		return false
	}
	e := strings.ToLower(err.Error())
	return strings.Contains(e, "busy") || strings.Contains(e, "locked")
}

func backoff(attempt int) time.Duration {
	return time.Duration(5<<attempt) * time.Millisecond // 5,10,20,40,80ms
}
