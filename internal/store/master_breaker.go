package store

import (
	"database/sql"
	"errors"
)

// MasterBreakerTripThreshold/WindowSeconds mirror agents.go's
// RestartTripThreshold pattern, applied to Master's OWN master_log outcomes
// via the singleton master_breaker row instead of a per-agent one (addendum
// spec §3.2).
const (
	MasterBreakerTripThreshold = 3
	MasterBreakerWindowSeconds = 600
)

// ErrMasterUnavailable is returned by master.Decompose/Review when the
// breaker is tripped -- callers must route to a distinct
// "master_unavailable" blocked reason, never retry silently.
var ErrMasterUnavailable = errors.New("master: circuit breaker tripped, calls paused pending owner reset")

func (s *Store) MasterBreakerTripped() (bool, error) {
	var tripped int
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT tripped FROM master_breaker WHERE id=1`).Scan(&tripped)
	})
	return tripped == 1, err
}

// BumpMasterBreaker records one Master call outcome. "ok" outcomes are a
// no-op (they neither bump the count nor reset it -- only ResetMasterBreaker
// clears state, matching the "never reset on a timer alone" rule already
// used for the per-agent breaker in v1 §4.2). A non-"ok" outcome bumps the
// window-scoped count exactly like BumpRestartCount (agents.go): an expired
// window starts fresh at 1, otherwise the count increments, and crossing
// MasterBreakerTripThreshold sets tripped=1.
func (s *Store) BumpMasterBreaker(outcome string) (tripped bool, err error) {
	if outcome == "ok" {
		return s.MasterBreakerTripped()
	}
	var count int
	err = s.Write(func(tx *sql.Tx) error {
		var curCount int
		var windowStart sql.NullInt64
		if e := tx.QueryRow(`SELECT trip_count, window_start FROM master_breaker WHERE id=1`).
			Scan(&curCount, &windowStart); e != nil {
			return e
		}
		var now int64
		if e := tx.QueryRow(`SELECT unixepoch()`).Scan(&now); e != nil {
			return e
		}
		expired := !windowStart.Valid || (now-windowStart.Int64) > MasterBreakerWindowSeconds
		if expired {
			count = 1
			_, e := tx.Exec(`UPDATE master_breaker SET trip_count=1, window_start=? WHERE id=1`, now)
			return e
		}
		count = curCount + 1
		trip := 0
		var trippedAt sql.NullInt64
		if count >= MasterBreakerTripThreshold {
			trip = 1
			trippedAt = sql.NullInt64{Int64: now, Valid: true}
		}
		// AND tripped=0 guards against a later window-expiry bump silently
		// un-tripping an already-tripped breaker: once tripped=1, only
		// ResetMasterBreaker may clear it (see doc comment above). Without
		// this guard, a bump landing in a fresh window with count still
		// below threshold would overwrite tripped=1 with trip=0 here.
		_, e := tx.Exec(`UPDATE master_breaker SET trip_count=?, tripped=?, tripped_at=? WHERE id=1 AND tripped=0`, count, trip, trippedAt)
		return e
	})
	if err != nil {
		return false, err
	}
	return count >= MasterBreakerTripThreshold, nil
}

// ResetMasterBreaker clears the breaker -- an explicit owner action only
// (Supervisor tab), never automatic. Once tripped, Decompose/Review refuse
// to call the LLM at all (they check MasterBreakerTripped up front), so
// BumpMasterBreaker cannot be reached again while tripped -- there is no
// risk of a later window-expiry bump silently clearing `tripped`.
func (s *Store) ResetMasterBreaker() error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE master_breaker SET trip_count=0, window_start=NULL, tripped=0, tripped_at=NULL WHERE id=1`)
		return err
	})
}
