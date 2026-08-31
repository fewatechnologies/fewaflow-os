// internal/store/briefings.go
package store

import (
	"database/sql"
	"strings"
	"time"
)

// TodayBriefing reads today's cached briefing, if one has already been
// generated. ok=false means none exists yet for today's date. date is the
// exact string the row was looked up (and, when found, stored) under --
// callers that surface a briefing to a client MUST key any date comparison
// off this value rather than recomputing "today" themselves (e.g. via
// JS's toISOString()), since a client in a different timezone would
// otherwise disagree with the server about which calendar day it is.
func (s *Store) TodayBriefing() (text string, date string, ok bool, err error) {
	today := time.Now().Format("2006-01-02")
	err = s.Read(func(db *sql.DB) error {
		e := db.QueryRow(`SELECT text FROM briefings WHERE date=?`, today).Scan(&text)
		if e == sql.ErrNoRows {
			return nil
		}
		return e
	})
	if err != nil {
		return "", "", false, err
	}
	return text, today, text != "", nil
}

// SaveBriefing writes one day's briefing. INSERT OR IGNORE, not UPDATE --
// the date PK makes this naturally idempotent for the daily ticker (Task
// 6's ensureTodayBriefing), and the FIRST generation for a date wins if two
// callers ever race, rather than the last.
func (s *Store) SaveBriefing(date, text string) error {
	return s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR IGNORE INTO briefings(date, text) VALUES(?,?)`, date, text)
		return err
	})
}

// RecentMasterLogSummary returns a plain-text digest of master_log rows and
// task status changes from the last `windowSeconds`, for Brief to hand the
// LLM as context. Deliberately NOT structured JSON -- this is prose input to
// a prose-summary prompt, not something a caller parses back.
func (s *Store) RecentMasterLogSummary(windowSeconds int64) (string, error) {
	var lines []string
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`
			SELECT decision_kind, output_summary, at FROM master_log
			WHERE at > unixepoch() - ? ORDER BY at ASC`, windowSeconds)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind, output string
			var at int64
			if err := rows.Scan(&kind, &output, &at); err != nil {
				return err
			}
			lines = append(lines, kind+": "+output)
		}
		return rows.Err()
	})
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "(no master_log activity in this window)", nil
	}
	return strings.Join(lines, "\n"), nil
}
