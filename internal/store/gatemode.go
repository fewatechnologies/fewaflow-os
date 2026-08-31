package store

import (
	"database/sql"
	"fmt"
)

// GateMode reads a gate's current enforcement level directly from SQLite.
// This is deliberately NOT the capability-file trick in internal/hook --
// that exists so a short-lived hook subprocess never opens SQLite. The
// daemon already holds the DB connection, so a direct read is both simpler
// and correct here.
func (s *Store) GateMode(name string) (string, error) {
	var mode string
	err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT mode FROM gates WHERE name=?`, name).Scan(&mode)
	})
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("gate %q not found", name)
	}
	return mode, err
}
